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

func TestRedirectOutputMoveToScratch(t *testing.T) {
	fsys, _, _ := gitFixture(t)
	status, out, stderr := runScript(t, fsys, "{ echo first; mv file.txt /scratch; echo last; } >file.txt; cat /scratch; test ! -e file.txt")
	if status != 0 || out != "first\n" || stderr != "" {
		t.Errorf("status %d, stdout %q, stderr %q", status, out, stderr)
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
