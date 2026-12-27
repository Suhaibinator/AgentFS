package shell

import (
	"errors"
	"io"
	"io/fs"
	"strings"
	"testing"
)

func TestRedirectOwnerPermissions(t *testing.T) {
	for _, tc := range []struct {
		script string
		mode   fs.FileMode
	}{
		{"cat <file", 0244},
		{"echo changed >file", 0466},
		{"echo changed >>file", 0466},
	} {
		t.Run(tc.script, func(t *testing.T) {
			fsys := syntaxWorkspace(t)
			if err := fsys.WriteFileMode(t.Context(), "file", []byte("original"), tc.mode); err != nil {
				t.Fatal(err)
			}
			status, out, stderr := runScript(t, fsys, tc.script)
			if status != 1 || out != "" || stderr != "bash: line 1: file: Permission denied\n" {
				t.Errorf("status %d, stdout %q, stderr %q", status, out, stderr)
			}
			if data, err := fsys.ReadFile(t.Context(), "file"); err != nil || string(data) != "original" {
				t.Errorf("file contents %q, err %v", data, err)
			}
		})
	}
}

func TestRedirectInputEditRollback(t *testing.T) {
	for _, tc := range []struct {
		edit, input string
	}{
		{"mv a.txt missing dir", "a.txt"},
		{"mv a.txt missing dir", "dir/a.txt"},
		{"cp a.txt missing dir", "dir/a.txt"},
		{"rm a.txt missing", "a.txt"},
		{"sed -i 's/alpha/bye/' a.txt missing", "a.txt"},
	} {
		t.Run(tc.edit+"/"+tc.input, func(t *testing.T) {
			fsys := syntaxWorkspace(t)
			script := "{ " + tc.edit + " || echo changed >" + tc.input + "; cat; } <" + tc.input
			status, out, stderr := runScript(t, fsys, script)
			if status != 0 || out != "changed\n" || stderr == "" {
				t.Errorf("status %d, stdout %q, stderr %q", status, out, stderr)
			}
		})
	}
}

func TestRedirectPatchRollback(t *testing.T) {
	fsys := syntaxWorkspace(t)
	const script = `echo one >f
{ apply_patch '*** Begin Patch
*** Update File: f
@@
-one
+two
*** Delete File: f
*** Delete File: missing
*** End Patch' || cat; echo next >f; cat f; } <f`
	status, out, stderr := runScript(t, fsys, script)
	if status != 0 || out != "one\nnext\n" || stderr == "" {
		t.Errorf("status %d, stdout %q, stderr %q", status, out, stderr)
	}
}

func TestRedirectInputMoveToScratch(t *testing.T) {
	fsys, _, _ := gitFixture(t)
	status, out, stderr := runScript(t, fsys, "{ mv file.txt /scratch; echo new >/scratch; cat; } <file.txt")
	if status != 0 || out != "base\n" || stderr != "" {
		t.Errorf("status %d, stdout %q, stderr %q", status, out, stderr)
	}
}

func TestRedirectOutputEditRollback(t *testing.T) {
	for _, edit := range []string{"mv a.txt missing dir", "rm a.txt missing", "sed -i s/first/changed/ a.txt missing"} {
		t.Run(edit, func(t *testing.T) {
			fsys := syntaxWorkspace(t)
			script := "{ echo first; " + edit + " || echo last; } >a.txt; cat a.txt"
			status, out, stderr := runScript(t, fsys, script)
			if status != 0 || out != "first\nlast\n" || stderr == "" {
				t.Errorf("status %d, stdout %q, stderr %q", status, out, stderr)
			}
		})
	}
}

func TestRedirectOutputLimitAfterCopy(t *testing.T) {
	ws := syntaxWorkspace(t)
	const contents = "abcdefghijklmnop"
	if err := ws.WriteFile(t.Context(), "big", []byte(contents)); err != nil {
		t.Fatal(err)
	}
	engine := New()
	engine.MaxIntermediateBytes = 8
	// The second echo fits at the writer's offset, but cp has already
	// extended the open file past the redirected file size limit.
	status, err := engine.Run(t.Context(), ws, "{ echo a; cp big out; echo b; } >out", io.Discard, io.Discard)
	if status != 1 || !errors.Is(err, ErrIntermediateLimit) {
		t.Fatalf("status %d, error %v", status, err)
	}
	if data, err := ws.ReadFile(t.Context(), "out"); err != nil || string(data) != contents {
		t.Fatalf("after copy = %q, error %v", data, err)
	}
}

func TestRedirectOutputMoveToScratch(t *testing.T) {
	fsys, _, _ := gitFixture(t)
	status, out, stderr := runScript(t, fsys, "{ echo first; mv file.txt /scratch; echo last; } >file.txt; cat /scratch; test ! -e file.txt")
	if status != 0 || out != "first\n" || stderr != "" {
		t.Errorf("status %d, stdout %q, stderr %q", status, out, stderr)
	}
}

func TestGitSwitchOpenFiles(t *testing.T) {
	for _, tc := range []struct{ script, want string }{
		{"{ git switch -q side; echo after; } >>file.txt; cat file.txt", "base\n"},
		{"{ git switch -q side; echo new >file.txt; cat; } <file.txt", "second\n"},
		{"{ git switch -q side; echo after; } >>new/x; test ! -e new/x", ""},
		{"{ git switch -q side; echo after; } >>dir/file.txt; cat dir/file.txt", "old\nafter\n"},
		{"{ git switch -q side; echo after >dir/file.txt; cat; } <dir/file.txt", "after\n"},
	} {
		t.Run(tc.script, func(t *testing.T) {
			f := newSwitchFixture(t)
			if err := f.provider.CreateBranch("project", "side", f.base); err != nil {
				t.Fatal(err)
			}
			status, out, diag := runScript(t, f.fs, tc.script)
			if status != 0 || out != tc.want || diag != "" || f.fs.State.Mounts["/project"].Branch != "side" {
				t.Fatalf("status %d, stdout %q, stderr %q, branch %q", status, out, diag, f.fs.State.Mounts["/project"].Branch)
			}
		})
	}
}

func TestGitSwitchProtectsPendingWrite(t *testing.T) {
	f := newSwitchFixture(t)
	status, out, diag := runScript(t, f.fs, "{ echo first; git switch -q --detach v1.0 || echo last; } >>file.txt; cat file.txt")
	if status != 0 || out != "second\nfirst\nlast\n" || !strings.Contains(diag, "would overwrite local changes") || f.mount().Branch != "main" {
		t.Fatalf("status %d, stdout %q, stderr %q, branch %q", status, out, diag, f.mount().Branch)
	}
}

func TestRedirectOutputBufferLimit(t *testing.T) {
	ws := syntaxWorkspace(t)
	engine := New()
	engine.MaxIntermediateBytes = 1024
	blobs := len(ws.State.Blobs)
	script := "for x in " + strings.Repeat("x ", 512) + "; do echo x; test -s out || exit 1; done >out"
	status, err := engine.Run(t.Context(), ws, script, io.Discard, io.Discard)
	if status != 0 || err != nil {
		t.Fatalf("status %d, error %v", status, err)
	}
	if count := len(ws.State.Blobs) - blobs; count > 2 {
		t.Fatalf("stored %d new blobs, want at most the empty and final files", count)
	}
	if data, err := ws.ReadFile(t.Context(), "out"); err != nil || string(data) != strings.Repeat("x\n", 512) {
		t.Fatalf("read %d bytes, err %v", len(data), err)
	}
	status, err = engine.Run(t.Context(), ws, "{ echo excess; } >>out", io.Discard, io.Discard)
	if status != 1 || !errors.Is(err, ErrIntermediateLimit) {
		t.Fatalf("oversized append: status %d, error %v", status, err)
	}
	if err := ws.State.Validate(); err != nil {
		t.Fatal(err)
	}
}
