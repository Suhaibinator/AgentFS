package shell

import (
	"bytes"
	"errors"
	"io/fs"
	"strings"
	"syscall"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

func TestTextReadPermissions(t *testing.T) {
	ctx := t.Context()
	ws := syntaxWorkspace(t)
	if err := ws.WriteFileMode(ctx, "unreadable", []byte("private\n"), 0); err != nil {
		t.Fatal(err)
	}
	if err := ws.WriteLink(ctx, "alias", []byte("unreadable"), fs.ModeSymlink|0777); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{"cat", "head", "tail", "wc -l", "cut -c1", "nl"} {
		for _, path := range []string{"unreadable", "alias"} {
			script := command + " " + path
			var out, diag bytes.Buffer
			status, err := New().Run(ctx, ws, script, &out, &diag)
			if err != nil || status != 1 || out.Len() != 0 || !strings.Contains(diag.String(), path) ||
				!strings.HasSuffix(diag.String(), ": Permission denied\n") {
				t.Errorf("%s: status=%d err=%v stdout=%q stderr=%q", script, status, err, &out, &diag)
			}
		}
	}
	for _, tc := range []struct{ script, wantOut, wantDiag string }{
		{"cut -c1 alias /dev/null dir '' a.txt", "a\n", "cut: alias: Permission denied\ncut: dir: Is a directory\ncut: '': No such file or directory\n"},
		{"nl -ba -w1 -s: a.txt alias /dev/null dir/a.txt", "1:alpha\n2:inner\n", "nl: alias: Permission denied\n"},
		{"cat ''", "", "cat: '': No such file or directory\n"},
		{"wc -l ''", "", "wc: invalid zero-length file name\n"},
	} {
		var out, diag bytes.Buffer
		status, err := New().Run(ctx, ws, tc.script, &out, &diag)
		if err != nil || status != 1 || out.String() != tc.wantOut || diag.String() != tc.wantDiag {
			t.Errorf("%s: status=%d err=%v stdout=%q stderr=%q", tc.script, status, err, &out, &diag)
		}
	}
}

func TestTextLinkBoundaries(t *testing.T) {
	ctx := t.Context()
	p := scm.NewMemory()
	state := vfs.NewState()
	for _, repo := range []string{"work", "other"} {
		pin, err := p.Seed(repo, "main", map[string][]byte{"file": []byte(repo + "\n")})
		if err != nil {
			t.Fatal(err)
		}
		state.Mounts["/"+repo] = vfs.Mount{Provider: "test", Repository: repo, Commit: pin}
	}
	state.Cwd = "/work"
	ws, err := vfs.Open(state, map[string]scm.Provider{"test": p})
	if err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{
		"local": "/work/file", "chain": "local", "outside": "/other/file",
		"up": "../other", "remote": "/other", "indirect": "up/file", "loop": "loop",
		"scratch": "/scratch", "/scratch": "/other/file",
	} {
		if err := ws.WriteLink(ctx, link, []byte(target), fs.ModeSymlink|0777); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := readTextFile(ctx, ws, "chain"); err != nil || string(got) != "work\n" {
		t.Fatalf("internal chain: %q, %v", got, err)
	}
	if _, err := readTextFile(ctx, ws, "loop"); !errors.Is(err, syscall.ELOOP) {
		t.Errorf("cycle: %v", err)
	}
	for _, name := range []string{"up/", "remote/", "up/file", "remote/file"} {
		for _, command := range []string{"ls -1 ", "tree "} {
			var out, diag bytes.Buffer
			status, err := New().Run(ctx, ws, command+name, &out, &diag)
			if err != nil || status != 2 || strings.Contains(out.String()+diag.String(), "other") {
				t.Errorf("%s%s: status=%d err=%v stdout=%q stderr=%q", command, name, status, err, &out, &diag)
			}
		}
	}
	for _, name := range []string{"outside", "up/file", "indirect", "scratch", "/scratch"} {
		if _, err := readTextFile(ctx, ws, name); !errors.Is(err, fs.ErrPermission) {
			t.Errorf("link %s: %v", name, err)
		}
		for _, command := range []string{"cat ", "cat <", "rg other ", "grep other "} {
			var out, diag bytes.Buffer
			status, err := New().Run(ctx, ws, command+name, &out, &diag)
			if err != nil || status == 0 || out.Len() != 0 || !strings.Contains(diag.String(), "Permission denied") || strings.Contains(diag.String(), "/other") {
				t.Errorf("%s%s: status=%d err=%v stdout=%q stderr=%q", command, name, status, err, &out, &diag)
			}
		}
	}
}

// Scratch can contain several authorized mounts. A walk through a scratch
// link must preserve the same boundary as resolving a single file.
func TestScratchLinkToMountParent(t *testing.T) {
	ctx := t.Context()
	p := scm.NewMemory()
	pin, err := p.Seed("other", "main", map[string][]byte{"private-name": []byte("confidential\n")})
	if err != nil {
		t.Fatal(err)
	}
	state := vfs.NewState()
	state.Mounts["/group/other"] = vfs.Mount{Provider: "test", Repository: "other", Commit: pin}
	ws, err := vfs.Open(state, map[string]scm.Provider{"test": p})
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.WriteLink(ctx, "/alias", []byte("/group"), fs.ModeSymlink|0777); err != nil {
		t.Fatal(err)
	}
	if err := ws.WriteFile(ctx, "/group/local", []byte("local\n")); err != nil {
		t.Fatal(err)
	}
	for _, script := range []string{
		"rg -l confidential /alias", "rg --files /alias", "grep -rl confidential /alias",
		"tree /alias/", "ls /alias/", "cat /alias/other/private-name",
	} {
		var out, diag bytes.Buffer
		status, err := New().Run(ctx, ws, script, &out, &diag)
		if err != nil || status == 0 || strings.Contains(out.String(), "private-name") ||
			strings.Contains(out.String(), "confidential") || strings.Contains(diag.String(), "/group/other") {
			t.Errorf("%s: status=%d err=%v stdout=%q stderr=%q", script, status, err, &out, &diag)
		}
	}
	var out, diag bytes.Buffer
	status, err := New().Run(ctx, ws, "cat /alias/local && rg -l confidential /group/other", &out, &diag)
	if err != nil || status != 0 || out.String() != "local\n/group/other/private-name\n" || diag.Len() != 0 {
		t.Errorf("direct access: status=%d err=%v stdout=%q stderr=%q", status, err, &out, &diag)
	}
}

func TestRecursiveLinkWalk(t *testing.T) {
	ctx := t.Context()
	ws := navigationFixture(t)
	if err := ws.Chdir(ctx, "/project"); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"alias": "pkg", "pkg/back": ".."} {
		if err := ws.WriteLink(ctx, link, []byte(target), fs.ModeSymlink|0777); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		script    string
		status    int
		out, diag string
	}{
		{"rg -l a.go alias", 0, "alias/a.go\n", ""},
		{"grep -rl a.go alias", 0, "alias/a.go\n", ""},
		{"rg -L -l a.go .", 2, "./alias/a.go\n./pkg/a.go\n", "rg: File system loop found: ./alias/back points to an ancestor .\nrg: File system loop found: ./pkg/back points to an ancestor .\n"},
		{"grep -Rl a.go .", 0, "./alias/a.go\n./pkg/a.go\n", "grep: ./alias/back: warning: recursive directory loop\ngrep: ./pkg/back: warning: recursive directory loop\n"},
		{"rg --no-messages -L -l a.go .", 2, "./alias/a.go\n./pkg/a.go\n", ""},
		{"grep -sRl a.go .", 0, "./alias/a.go\n./pkg/a.go\n", ""},
	} {
		var out, diag bytes.Buffer
		status, err := New().Run(ctx, ws, tc.script, &out, &diag)
		if err != nil || status != tc.status || out.String() != tc.out || diag.String() != tc.diag {
			t.Errorf("%s: status=%d err=%v stdout=%q stderr=%q", tc.script, status, err, &out, &diag)
		}
	}
}
