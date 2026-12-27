package vfs_test

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

const (
	repository = "org/demo"
	mountPath  = "/work/project"
)

type observedProvider struct {
	scm.Provider
	trees, files []string
}

func (p *observedProvider) ReadDir(ctx context.Context, repo, commit, dir string) ([]scm.Entry, error) {
	p.trees = append(p.trees, dir)
	return p.Provider.ReadDir(ctx, repo, commit, dir)
}

func (p *observedProvider) ReadFile(ctx context.Context, repo, commit, file string) ([]byte, error) {
	p.files = append(p.files, file)
	return p.Provider.ReadFile(ctx, repo, commit, file)
}

func openWorkspace(t *testing.T, files map[string][]byte) (*vfs.FS, *scm.Memory, *observedProvider) {
	t.Helper()
	repos := scm.NewMemory()
	commit, err := repos.Seed(repository, "main", files)
	if err != nil {
		t.Fatal(err)
	}
	source := &observedProvider{Provider: repos}
	state := vfs.NewState()
	state.Mounts[mountPath] = vfs.Mount{
		Provider: "test", Repository: repository, Branch: "main", Commit: commit,
	}
	w, err := vfs.Open(state, map[string]scm.Provider{"test": source})
	if err != nil {
		t.Fatal(err)
	}
	return w, repos, source
}

func TestBufferedWritesView(t *testing.T) {
	w, _, _ := openWorkspace(t, map[string][]byte{"file": []byte("base")})
	w.State.Cwd = mountPath
	if err := w.WriteFile(t.Context(), "file", []byte("saved")); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteLink(t.Context(), "link", []byte("file"), fs.ModeSymlink|0777); err != nil {
		t.Fatal(err)
	}
	pending := []byte("open")
	view := w.WithBufferedWrites(func(p string) ([]byte, bool) {
		if p != mountPath+"/file" {
			t.Errorf("unexpected buffer lookup %q", p)
		}
		return pending, true
	})
	checkFile(t, view, "./file", "open")
	checkFile(t, w, "file", "saved")
	if data, err := view.BaseFile(t.Context(), "file"); err != nil || string(data) != "base" {
		t.Fatalf("base read %q, %v", data, err)
	}
	if data, err := view.ReadBlob(t.Context(), "link"); err != nil || string(data) != "file" {
		t.Fatalf("link read %q, %v", data, err)
	}
	if _, err := view.ReadFile(t.Context(), "missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing file: %v", err)
	}
	data, err := view.ReadBlob(t.Context(), "file")
	if err != nil || string(data) != "open" {
		t.Fatalf("working blob %q, %v", data, err)
	}
	data[0] = 'x'
	checkFile(t, view, "file", "open")
}

func TestFlushBufferedWrite(t *testing.T) {
	ctx := t.Context()
	w, _, _ := openWorkspace(t, nil)
	w.State.Cwd = mountPath
	if err := w.WriteFileMode(ctx, "out", nil, 0755); err != nil {
		t.Fatal(err)
	}
	if err := w.Touch(ctx, "out", false); err != nil {
		t.Fatal(err)
	}
	stamp := w.State.Modified[mountPath+"/out"]
	if err := w.Touch(ctx, "marker", true); err != nil {
		t.Fatal(err)
	}
	clock := w.State.ModificationClock
	if err := w.FlushBufferedWrite(ctx, "out", []byte("changed")); err != nil {
		t.Fatal(err)
	}
	checkFile(t, w, "out", "changed")
	if entry, err := w.Stat(ctx, "out"); err != nil || entry.Mode.Perm() != 0755 {
		t.Fatalf("flushed mode %v, err %v", entry.Mode, err)
	}
	if w.State.Modified[mountPath+"/out"] != stamp || w.State.ModificationClock != clock {
		t.Fatal("flushing changed the file timestamp or modification clock")
	}
	if err := w.FlushBufferedWrite(ctx, "missing", nil); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("flush missing: %v", err)
	}
	if _, err := w.Stat(ctx, "missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stat missing: %v", err)
	}
}

func checkFile(t *testing.T, w *vfs.FS, name, want string) {
	t.Helper()
	data, err := w.ReadFile(context.Background(), name)
	if err != nil || string(data) != want {
		t.Fatalf("read %q = %q, %v; want %q", name, data, err, want)
	}
}

func checkDir(t *testing.T, w *vfs.FS, name string, want ...string) {
	t.Helper()
	entries, err := w.ReadDir(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(entries))
	for _, e := range entries {
		got = append(got, e.Name)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("directory %q = %v, want %v", name, got, want)
	}
}

func TestMountTraversalIsLazyAndPinned(t *testing.T) {
	w, repos, source := openWorkspace(t, map[string][]byte{
		"dir/readme":    []byte("original"),
		"unvisited/big": []byte("unrelated"),
	})
	ctx := context.Background()
	checkDir(t, w, "/", "work")
	checkDir(t, w, "/work", "project")
	if len(source.trees) != 0 || len(source.files) != 0 {
		t.Fatalf("synthetic mount parents caused remote reads: %v %v", source.trees, source.files)
	}
	initial := w.State.Mounts[mountPath].Commit
	_, err := repos.Publish(ctx, repository, "main", initial, []scm.Change{{Path: "dir/readme", Data: []byte("upstream edit")}}, "advance main")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Chdir(ctx, "work/project/dir"); err != nil {
		t.Fatal(err)
	}
	checkDir(t, w, ".", "readme")
	if len(source.files) != 0 || slices.Contains(source.trees, "unvisited") {
		t.Fatalf("listing fetched file contents or unrelated trees: %v %v", source.trees, source.files)
	}
	checkFile(t, w, "./readme", "original")
	if !slices.Equal(source.files, []string{"dir/readme"}) || len(w.State.Blobs) != 0 {
		t.Fatalf("reading a remote file should fetch only its blob and keep it out of state: reads %v, blobs %d", source.files, len(w.State.Blobs))
	}
	for _, name := range []string{"/work", mountPath, "/"} {
		if err := w.Remove(ctx, name, true); err == nil {
			t.Errorf("removing mount boundary %q succeeded", name)
		}
	}
}

type treeStatProvider struct {
	scm.Provider
	dirs []string
	err  error
}

func (p *treeStatProvider) LookupTreeEntry(ctx context.Context, repo, commit, dir, name string) (scm.TreeEntry, bool, error) {
	p.dirs = append(p.dirs, dir)
	if p.err != nil {
		return scm.TreeEntry{}, false, p.err
	}
	e, ok, err := scm.LookupTreeEntry(ctx, p.Provider, repo, commit, dir, name)
	if ok {
		e.OID = "remote"
	}
	return e, ok, err
}

func TestBaseTreeStatUsesOnlyRemoteLeafIDs(t *testing.T) {
	ctx := t.Context()
	w, _, source := openWorkspace(t, map[string][]byte{"dir/file": []byte("head")})
	p := &treeStatProvider{Provider: source}
	w, err := vfs.Open(w.State, map[string]scm.Provider{"test": p})
	if err != nil {
		t.Fatal(err)
	}
	name := mountPath + "/dir/file"
	if err := w.WriteFileMode(ctx, name, []byte("local"), 0o755); err != nil {
		t.Fatal(err)
	}
	e, err := w.BaseTreeStat(ctx, name)
	if err != nil || e.Name != "file" || e.Mode != 0o644 || e.OID != "remote" || !slices.Equal(p.dirs, []string{"dir"}) || len(source.files) != 0 {
		t.Fatalf("remote stat = %v, %v, tree lookups %q, file reads %q", e, err, p.dirs, source.files)
	}
	p.err = errors.New("provider details")
	var reported error
	ctx = vfs.WithReadErrorHandler(ctx, func(err error) { reported = err })
	if _, err := w.BaseTreeStat(ctx, name); !errors.Is(err, p.err) || reported != p.err || err.Error() == p.err.Error() {
		t.Fatalf("provider failure = %v, reported %v", err, reported)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := w.BaseTreeStat(canceled, name); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled lookup: %v", err)
	}
	w.State.Pending[mountPath] = []vfs.LocalCommit{{ID: "local", Changes: w.State.Overlay}}
	for _, path := range []string{name, mountPath, vfs.NullDevice} {
		want, err := w.BaseStat(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		e, err := w.BaseTreeStat(ctx, path)
		if err != nil || e.Entry() != want || e.OID != "" {
			t.Errorf("local stat %q = %v, %v", path, e, err)
		}
	}
}

func TestBaseTreeStatOmitsDirectoryIDs(t *testing.T) {
	ctx := t.Context()
	w, _, source := openWorkspace(t, map[string][]byte{"dir/a": []byte("a"), "dir/b": []byte("b")})
	w, err := vfs.Open(w.State, map[string]scm.Provider{"test": &treeStatProvider{Provider: source}})
	if err != nil {
		t.Fatal(err)
	}
	const dir = mountPath + "/dir"
	check := func() {
		t.Helper()
		e, err := w.BaseTreeStat(ctx, dir)
		if err != nil || !e.Mode.IsDir() || e.Name != "dir" || e.OID != "" {
			t.Fatalf("directory stat = %v, %v", e, err)
		}
	}
	check()
	// The directory still resolves remotely after a local child deletion.
	w.State.Pending[mountPath] = []vfs.LocalCommit{{ID: "local", Changes: map[string]vfs.Node{
		dir + "/a": {Kind: vfs.Delete},
	}}}
	if entries, err := w.BaseDir(ctx, dir); err != nil || len(entries) != 1 || entries[0].Name != "b" {
		t.Fatalf("directory after deletion = %v, %v", entries, err)
	}
	check()
	if _, err := w.BaseTreeStat(ctx, dir+"/a"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("deleted child: %v", err)
	}
	if e, err := w.BaseTreeStat(ctx, dir+"/b"); err != nil || e.OID != "remote" {
		t.Errorf("unchanged child = %v, %v", e, err)
	}
}

func TestRecursiveDeletionSurvivesDirectoryRecreationAndRestore(t *testing.T) {
	w, _, source := openWorkspace(t, map[string][]byte{
		"dir/a": []byte("a"), "dir/nested/b": []byte("b"), "keep": []byte("keep"),
	})
	ctx := context.Background()
	if err := w.Chdir(ctx, mountPath); err != nil {
		t.Fatal(err)
	}
	if err := w.Remove(ctx, "dir", true); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Stat(ctx, "dir/a"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stat removed descendant = %v", err)
	}
	if err := w.Mkdir(ctx, "dir/nested", true); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteFile(ctx, "dir/nested/c", []byte("fresh")); err != nil {
		t.Fatal(err)
	}
	w.State.Prune()
	data, err := vfs.EncodeState(w.State, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := vfs.DecodeState(data, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	next, err := vfs.Open(restored, map[string]scm.Provider{"test": source})
	if err != nil {
		t.Fatal(err)
	}
	checkDir(t, next, ".", "dir", "keep")
	checkDir(t, next, "dir", "nested")
	checkDir(t, next, "dir/nested", "c")
	checkFile(t, next, "dir/nested/c", "fresh")
	checkFile(t, next, "keep", "keep")
}

func TestHeadAndWorkingTreeUseIndependentContent(t *testing.T) {
	w, _, _ := openWorkspace(t, map[string][]byte{"file": []byte("remote")})
	ctx := context.Background()
	name := mountPath + "/file"
	write := func(data string) {
		t.Helper()
		if err := w.WriteFile(ctx, name, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	write("commit")
	w.State.Pending[mountPath] = []vfs.LocalCommit{{
		ID: "local", Message: "update", Changes: map[string]vfs.Node{name: w.State.Overlay[name]},
	}}
	delete(w.State.Overlay, name)
	checkFile(t, w, name, "commit")
	write("index")
	w.State.Index[name] = w.State.Overlay[name]
	write("working")
	head, err := w.BaseFile(ctx, name)
	if err != nil || string(head) != "commit" {
		t.Fatalf("head = %q, %v", head, err)
	}
	if got := string(w.State.Blobs[w.State.Index[name].Ref]); got != "index" {
		t.Fatalf("writing file changed index to %q", got)
	}
	checkFile(t, w, name, "working")
	if err := w.Remove(ctx, name, false); err != nil {
		t.Fatal(err)
	}
	if _, err := w.ReadFile(ctx, name); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("read after removal = %v", err)
	}
	head, err = w.BaseFile(ctx, name)
	if err != nil || string(head) != "commit" {
		t.Fatalf("deletion changed head = %q, %v", head, err)
	}
}

func TestScratchPathsAdjacentToMountUseSegmentBoundaries(t *testing.T) {
	w, _, source := openWorkspace(t, map[string][]byte{"main": []byte("remote")})
	ctx := context.Background()
	if err := w.Mkdir(ctx, "/work/project-notes/drafts", true); err != nil {
		t.Fatal(err)
	}
	if err := w.Chdir(ctx, "/work/project-notes/drafts"); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteFile(ctx, "../notes", []byte("scratch")); err != nil {
		t.Fatal(err)
	}
	checkFile(t, w, "../notes", "scratch")
	checkDir(t, w, "/work", "project", "project-notes")
	if len(source.files) != 0 || len(source.trees) != 0 {
		t.Fatalf("scratch operation touched adjacent mount: %v %v", source.trees, source.files)
	}
}

func TestExecutableEditAndSymlinkTraversal(t *testing.T) {
	w, repos, _ := openWorkspace(t, map[string][]byte{"private/secret": []byte("private")})
	ctx := context.Background()
	mount := w.State.Mounts[mountPath]
	id, err := repos.Publish(ctx, repository, mount.Branch, mount.Commit, []scm.Change{
		{Path: "run", Data: []byte("before"), Mode: 0o755},
		{Path: "alias", Data: []byte("private"), Mode: fs.ModeSymlink | 0o777},
	}, "add executable and link")
	if err != nil {
		t.Fatal(err)
	}
	mount.Commit = id
	w.State.Mounts[mountPath] = mount
	if err := w.Chdir(ctx, mountPath); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteFile(ctx, "run", []byte("after")); err != nil {
		t.Fatal(err)
	}
	entry, err := w.Stat(ctx, "run")
	if err != nil || entry.Mode.Perm()&0o111 == 0 {
		t.Fatalf("updated executable mode = %v, %v", entry.Mode, err)
	}
	link, err := w.BaseBlob(ctx, "alias")
	if err != nil || string(link) != "private" {
		t.Fatalf("Git symlink blob = %q, %v", link, err)
	}
	if _, err := w.ReadFile(ctx, "alias"); err == nil {
		t.Fatal("read a symbolic link as a regular file")
	}
	if _, err := w.ReadFile(ctx, "alias/secret"); err == nil {
		t.Fatal("read traversed symbolic link")
	}
	if _, err := w.BaseTreeStat(ctx, "alias/secret"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("tree stat through symbolic link: %v", err)
	}
	if err := w.WriteFile(ctx, "alias/secret", []byte("overwritten")); err == nil {
		t.Fatal("write traversed symbolic link")
	}
	mode := fs.ModeSymlink | 0o777
	if err := w.WriteLink(ctx, mountPath, []byte("private"), mode); err == nil {
		t.Fatal("link shadowed mount")
	}
	if err := w.WriteLink(ctx, "alias/another", []byte("private"), mode); err == nil {
		t.Fatal("link creation traversed symbolic link")
	}
	if err := w.WriteLink(ctx, "run", []byte("private"), mode); err != nil {
		t.Fatal(err)
	}
	entry, err = w.Stat(ctx, "run")
	if err != nil || entry.Mode != mode {
		t.Fatalf("replacement link mode = %v, error = %v", entry.Mode, err)
	}
	if target, err := w.ReadBlob(ctx, "run"); err != nil || string(target) != "private" {
		t.Fatalf("replacement link blob = %q, error = %v", target, err)
	}
	if err := w.WriteFile(ctx, "run", []byte("overwritten")); err == nil {
		t.Fatal("regular write replaced symbolic link")
	}
	if err := w.State.Validate(); err != nil {
		t.Fatal(err)
	}
	checkFile(t, w, "private/secret", "private")
}

func TestStagedAdditionCanRemainDeletedAfterCommit(t *testing.T) {
	w, _, _ := openWorkspace(t, map[string][]byte{})
	ctx := context.Background()
	p := mountPath + "/new"
	if err := w.WriteFile(ctx, p, []byte("staged")); err != nil {
		t.Fatal(err)
	}
	w.State.Index[p] = w.State.Overlay[p]
	if err := w.Remove(ctx, p, false); err != nil {
		t.Fatal(err)
	}
	w.State.Pending[mountPath] = []vfs.LocalCommit{{ID: "local", Changes: w.State.Index}}
	w.State.Index = nil
	checkDir(t, w, mountPath)
	head, err := w.BaseFile(ctx, p)
	if err != nil || string(head) != "staged" {
		t.Fatalf("BaseFile = %q, %v", head, err)
	}
}

func TestCommitReplacesFileWithDirectory(t *testing.T) {
	w, _, _ := openWorkspace(t, map[string][]byte{"swap": []byte("old")})
	ctx := context.Background()
	p := mountPath + "/swap"
	if err := w.Remove(ctx, p, false); err != nil {
		t.Fatal(err)
	}
	if err := w.Mkdir(ctx, p, false); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteFile(ctx, p+"/new", []byte("inside")); err != nil {
		t.Fatal(err)
	}
	w.State.Pending[mountPath] = []vfs.LocalCommit{{ID: "local", Changes: map[string]vfs.Node{
		p: {Kind: vfs.Delete}, p + "/new": w.State.Overlay[p+"/new"],
	}}}
	w.State.Overlay = nil
	checkDir(t, w, mountPath, "swap")
	checkDir(t, w, p, "new")
	checkFile(t, w, p+"/new", "inside")
}

// /dev is synthesized and reserved, so serialized state cannot place a mount
// or a node there.
func TestStateRejectsReservedDeviceDirectory(t *testing.T) {
	for name, mutate := range map[string]func(*vfs.State){
		"mount":   func(s *vfs.State) { s.Mounts["/dev"] = vfs.Mount{Provider: "p", Repository: "r", Commit: "c"} },
		"overlay": func(s *vfs.State) { s.Overlay["/dev/tty"] = vfs.Node{Kind: vfs.Dir, Mode: fs.ModeDir | 0755} },
	} {
		state := vfs.NewState()
		mutate(state)
		if err := state.Validate(); err == nil {
			t.Errorf("%s under /dev was accepted", name)
		}
	}
}
