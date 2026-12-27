package snapshot_test

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/internal/searchscope"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/vfs"
)

func searchWorkspace(t *testing.T, provider scm.Provider, pin string) *vfs.FS {
	t.Helper()
	state := vfs.NewState()
	state.Cwd = "/repo"
	state.Mounts[state.Cwd] = vfs.Mount{Provider: "test", Repository: "repo", Commit: pin}
	ws, err := vfs.Open(state, map[string]scm.Provider{"test": provider})
	if err != nil {
		t.Fatal(err)
	}
	return ws
}

func TestCachedSearchRead(t *testing.T) {
	files := map[string]gitFile{"plain": {data: "base\n"}, "link": {data: "plain", mode: "120000"}}
	w := newWorld(t, files, files, worldOptions{})
	ctx, ws := t.Context(), searchWorkspace(t, w.provider, w.pin)
	check := func(view *vfs.FS, literal, want string) {
		t.Helper()
		data, err := view.ReadFileForSearch(ctx, "plain", []byte(literal))
		if err != nil || string(data) != want {
			t.Fatalf("search read for %q = %q, %v, want %q", literal, data, err, want)
		}
		if len(data) > 0 {
			data[0] = 'X'
		}
	}
	check(ws, "absent", "base\n") // Cold reads still use the pinned provider.
	w.prepare(t)
	check(ws, "absent", "")
	check(ws, "base", "base\n")
	check(ws, "", "base\n")
	data, err := ws.ReadFile(ctx, "plain")
	if err != nil || string(data) != "base\n" {
		t.Fatalf("ordinary read after mutating search results = %q, %v", data, err)
	}
	data[0] = 'X'
	check(ws, "base", "base\n")
	// A wrapper implementing only ordinary reads must receive the full file.
	wrapped := &countedProvider{Provider: w.provider}
	check(searchWorkspace(t, wrapped, w.pin), "absent", "base\n")
	for _, name := range []string{"link", "link/../plain", "plain/", "missing"} {
		if _, err := ws.ReadFileForSearch(ctx, name, []byte("absent")); err == nil {
			t.Errorf("search read of %q succeeded", name)
		}
	}
	reader := w.provider.(searchscope.FileReader)
	if _, err := reader.ReadFileForSearch(ctx, "repo", w.pin, "../plain", []byte("absent")); !errors.Is(err, fs.ErrInvalid) {
		t.Fatalf("invalid path error = %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := reader.ReadFileForSearch(cancelled, "repo", w.pin, "plain", []byte("absent")); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled read error = %v", err)
	}
	buffered := ws.WithBufferedWrites(func(name string) ([]byte, bool) {
		return []byte("buffered"), name == "/repo/plain"
	})
	check(buffered, "buffered", "buffered")
	if err := ws.WriteFile(ctx, "plain", []byte("pending")); err != nil {
		t.Fatal(err)
	}
	check(ws, "pending", "pending")
	ws.State.Pending["/repo"] = []vfs.LocalCommit{{ID: "local", Changes: ws.State.Overlay}}
	ws.State.Overlay = nil
	check(ws, "pending", "pending")
}

func TestCachedLiteralSearch(t *testing.T) {
	files := map[string]gitFile{
		"plain": {data: "other\n"},
		"latin": {data: "caf\xe9\n"},
		"le":    {data: "\xff\xfeh\x00i\x00\n\x00"},
		"be":    {data: "\xfe\xff\x00h\x00i\x00\n"},
		"utf8":  {data: "\ufeffhi\n"},
	}
	w := newWorld(t, files, files, worldOptions{})
	ws, engine := searchWorkspace(t, w.provider, w.pin), shell.New()
	for _, tc := range []struct {
		command string
		status  int
		out     string
		diag    string
	}{
		{"rg -F hi", 0, "be:hi\nle:hi\nutf8:hi\n", ""},
		{"rg -F -E windows-1252 café latin", 0, "café\n", ""},
		{"rg -F -g plain absent", 1, "", ""},
		{"rg -F --max-filesize=1 absent", 2, "", "No files were searched"},
		{"rg --files --max-filesize=5", 0, "latin\n", ""},
		{"rg -Fv absent plain", 0, "other\n", ""},
	} {
		var out, diag bytes.Buffer
		status, err := engine.Run(t.Context(), ws, tc.command, &out, &diag)
		diagOK := diag.Len() == 0
		if tc.diag != "" {
			diagOK = strings.Contains(diag.String(), tc.diag)
		}
		if err != nil || status != tc.status || out.String() != tc.out || !diagOK {
			t.Errorf("%q = status %d, error %v, stdout %q, stderr %q", tc.command, status, err, &out, &diag)
		}
	}
	if w.fetches.Load() != 1 || w.base.reads != 0 {
		t.Fatalf("searches made %d archive requests and %d pinned reads", w.fetches.Load(), w.base.reads)
	}
}
