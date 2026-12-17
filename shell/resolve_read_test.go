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
		"up": "../other", "indirect": "up/file", "loop": "loop",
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
