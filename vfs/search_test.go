package vfs_test

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

func TestSearchIndexLayers(t *testing.T) {
	w, _, _ := openWorkspace(t, map[string][]byte{
		"dir/base": []byte("remote"), "dir/gone": nil, "swap": nil,
		"barrier/old": nil, "hidden/old": nil,
	})
	ctx := t.Context()
	w.State.Cwd = mountPath
	if err := w.WriteFileMode(ctx, "seed", []byte("local"), 0755); err != nil {
		t.Fatal(err)
	}
	file := w.State.Overlay[w.Abs("seed")]
	deleted := vfs.Node{Kind: vfs.Delete}
	w.State.Pending[mountPath] = []vfs.LocalCommit{
		{ID: "old", Changes: map[string]vfs.Node{
			w.Abs("dir/pending"):     file,
			w.Abs("barrier/pending"): file,
			w.Abs("hidden"):          file,
			w.Abs("swap"):            deleted,
			w.Abs("swap/sub/file"):   file,
		}},
		{ID: "new", Changes: map[string]vfs.Node{
			w.Abs("barrier"):     deleted,
			w.Abs("hidden/new"):  file,
			w.Abs("dir/gone"):    deleted,
			w.Abs("absent/gone"): deleted,
		}},
	}
	w.State.Overlay = map[string]vfs.Node{
		w.Abs("barrier/deep/new"):     file,
		w.Abs("blocked"):              file,
		w.Abs("blocked/sub"):          file,
		w.Abs("dir/local"):            file,
		w.Abs("dir!"):                 file,
		w.Abs("dir0"):                 file,
		w.Abs("dir/empty"):            {Kind: vfs.Dir},
		w.Abs("swap/sub/file"):        deleted,
		w.Abs("swap/sub/replacement"): file,
		"/scratch/nested/file":        file,
	}
	if err := w.State.Validate(); err != nil {
		t.Fatal(err)
	}
	buffer := "first"
	indexed := w.WithBufferedWrites(func(name string) ([]byte, bool) {
		return []byte(buffer), name == w.Abs("dir/local")
	}).WithSearchIndex()

	// Listing the mount populates the indexes for all three layers.
	checkDir(t, indexed, ".", "barrier", "blocked", "dir", "dir!", "dir0", "hidden", "swap")
	checkDir(t, indexed, "dir", "base", "empty", "local", "pending")
	checkDir(t, indexed, "barrier", "deep")
	checkDir(t, indexed, "hidden", "new")
	checkDir(t, indexed, "swap", "sub")
	checkDir(t, indexed, "swap/sub", "replacement")
	checkDir(t, indexed, "/", "scratch", "work")
	checkDir(t, indexed, "/scratch", "nested")
	checkFile(t, indexed, "blocked", "local")
	checkFile(t, indexed, "dir/base", "remote")
	checkFile(t, indexed, "dir/pending", "local")
	checkFile(t, indexed, "dir/local", "first")
	buffer = "second"
	checkFile(t, indexed, "dir/local", "second")
	checkFile(t, indexed, "barrier/deep/new", "local")
	for _, path := range []string{"absent", "blocked/sub", "dir/gone", "swap/sub/file", "barrier/pending", "barrier/old", "hidden/old"} {
		if _, err := indexed.Stat(ctx, path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("stat %s: %v, want missing", path, err)
		}
	}
	if entry, err := indexed.Stat(ctx, "dir/pending"); err != nil || entry.Mode != 0755 {
		t.Fatalf("pending mode = %v, %v", entry.Mode, err)
	}
	if data, err := indexed.BaseFile(ctx, "swap/sub/file"); err != nil || string(data) != "local" {
		t.Fatalf("base file = %q, %v", data, err)
	}

	// Edits can change the public state in place between commands.
	delete(w.State.Overlay, w.Abs("dir/local"))
	w.State.Overlay[w.Abs("dir/after")] = file
	w.State.Pending[mountPath][0].Changes[w.Abs("dir/pending")] = deleted
	for _, view := range []*vfs.FS{w, w.WithSearchIndex()} {
		checkDir(t, view, "dir", "after", "base", "empty")
	}
}

func TestSearchIndexDeepImpliedDirectory(t *testing.T) {
	state := vfs.NewState()
	state.Overlay["/deep"+strings.Repeat("/sub", 100_000)] = vfs.Node{Kind: vfs.Dir}
	w, err := vfs.Open(state, nil)
	if err != nil {
		t.Fatal(err)
	}
	indexed := w.WithSearchIndex()
	checkDir(t, indexed, "/", "deep")
	checkDir(t, indexed, "/deep", "sub")
	checkDir(t, indexed, "/deep/sub", "sub")
}

type searchReadDirProvider struct {
	scm.Provider
	onRead func()
}

func (p *searchReadDirProvider) ReadDir(ctx context.Context, repo, commit, dir string) ([]scm.Entry, error) {
	if p.onRead != nil {
		edit := p.onRead
		p.onRead = nil
		edit()
	}
	return p.Provider.ReadDir(ctx, repo, commit, dir)
}

func TestSearchRechecksIndexAfterProviderRead(t *testing.T) {
	w, _, source := openWorkspace(t, map[string][]byte{"base": nil})
	if err := w.WriteFile(t.Context(), mountPath+"/seed", nil); err != nil {
		t.Fatal(err)
	}
	indexed := w.WithSearchIndex()
	checkDir(t, indexed, mountPath, "base", "seed")
	source.Provider = &searchReadDirProvider{Provider: source.Provider, onRead: func() {
		if err := w.Remove(t.Context(), mountPath+"/seed", false); err != nil {
			t.Fatal(err)
		}
		if err := w.WriteFile(t.Context(), mountPath+"/new", nil); err != nil {
			t.Fatal(err)
		}
		// The nested lookup invalidates the index, but the outer ReadDir
		// still holds the old layers and the overlay size hasn't changed.
		if _, err := indexed.Stat(t.Context(), mountPath+"/new"); err != nil {
			t.Fatal(err)
		}
	}}
	checkDir(t, indexed, mountPath, "base", "new")
}
