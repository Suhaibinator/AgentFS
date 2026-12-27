package snapshot_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/snapshot"
)

// manyDirs is a commit with an export-ignored .gitignore in each of n
// directories, and the archive of it, which leaves those files out. Every
// directory of the archive but one thus differs from the commit's tree.
func manyDirs(n int) (committed, archived map[string]gitFile) {
	committed = map[string]gitFile{".gitattributes": {data: ".gitignore export-ignore\n"}, "small/a.c": {data: "TODO\n"}}
	for i := range n {
		committed[fmt.Sprintf("pkg%03d/.gitignore", i)] = gitFile{data: "*.o\n"}
		committed[fmt.Sprintf("pkg%03d/main.c", i)] = gitFile{data: fmt.Sprintf("TODO %d\n", i)}
	}
	return committed, without(committed, func(name string) bool { return path.Base(name) == ".gitignore" })
}

func onlyReadTree(archive *snapshot.Archive) { archive.ReadTreeRecursive = nil }

// An archive that differs from the commit's tree in hundreds of directories
// costs one tree request to verify, and each file it left out costs one
// blob request, once.
func TestVerificationListsTheTreeInOneRequest(t *testing.T) {
	for _, dirs := range []int{100, 300} {
		t.Run(fmt.Sprint(dirs), func(t *testing.T) {
			committed, archived := manyDirs(dirs)
			w := newWorld(t, committed, archived, worldOptions{})
			differences := w.requireAccepted(t)
			if w.listings.Load() != 1 || w.treeReads.Load() != 0 || differences.TreeRequests != 1 {
				t.Fatalf("verification made %d listings and %d tree reads, and reported %d", w.listings.Load(), w.treeReads.Load(), differences.TreeRequests)
			}
			if differences.OnDemand != dirs || len(differences.Rewritten) != 0 {
				t.Fatalf("differences = %+v, want %d left-out files", differences, dirs)
			}
			for range 2 {
				if got := w.readFile(t, "pkg007/.gitignore"); got != "*.o\n" {
					t.Fatalf("left-out file = %q", got)
				}
			}
			if got := w.readFile(t, "pkg007/main.c"); got != "TODO 7\n" {
				t.Fatalf("archived file = %q", got)
			}
			want := []scm.Entry{{Name: ".gitignore", Mode: 0o644}, {Name: "main.c", Mode: 0o644}}
			if got := w.readDir(t, "pkg007"); !slices.Equal(got, want) {
				t.Fatalf("directory = %v, want %v", got, want)
			}
			if w.blobReads.Load() != 1 || w.base.reads != 0 || w.fetches.Load() != 1 || w.listings.Load() != 1 {
				t.Fatalf("reads cost %d blob requests, %d provider reads, %d fetches and %d listings",
					w.blobReads.Load(), w.base.reads, w.fetches.Load(), w.listings.Load())
			}
		})
	}
}

// Where the provider cannot list the whole tree in one request, or cuts the
// listing short, the directories that differ are read one by one, and no
// more than 32 of them.
func TestTreeReadsAreBounded(t *testing.T) {
	// The listing holds .gitattributes and the first n directories in full.
	// The root and the directories after them are missing or incomplete.
	cutAfter := func(n int) func(*snapshot.Archive) {
		return func(archive *snapshot.Archive) {
			whole := archive.ReadTreeRecursive
			archive.ReadTreeRecursive = func(ctx context.Context, id string) ([]snapshot.TreeEntry, error) {
				entries, err := whole(ctx, id)
				return entries[:1+3*n], err
			}
		}
	}
	for _, test := range []struct {
		name      string
		dirs      int
		adjust    func(*snapshot.Archive)
		treeReads int64
		reason    string // empty when the archive is accepted
	}{
		// The root and 31 directories.
		{"at the bound", 31, onlyReadTree, 32, ""},
		{"over the bound", 32, onlyReadTree, 32, "differs from the commit's tree in more than 32 directories"},
		{"far over the bound", 300, onlyReadTree, 32, "differs from the commit's tree in more than 32 directories"},
		// The root and the 20 directories that the listing lacks.
		{"partial listing", 40, cutAfter(20), 21, ""},
		{"partial listing at the bound", 51, cutAfter(20), 32, ""},
		{"partial listing over the bound", 52, cutAfter(20), 32, "differs from the commit's tree in more than 32 directories"},
		{"partial listing without a tree reader", 40, func(archive *snapshot.Archive) {
			cutAfter(20)(archive)
			archive.ReadTree = nil
		}, 0, `lacks tree`},
	} {
		t.Run(test.name, func(t *testing.T) {
			committed, archived := manyDirs(test.dirs)
			w := newWorld(t, committed, archived, worldOptions{adjust: test.adjust})
			if test.reason == "" {
				differences := w.requireAccepted(t)
				if differences.OnDemand != test.dirs || int64(differences.TreeRequests) != w.treeReads.Load()+w.listings.Load() {
					t.Fatalf("differences = %+v with %d tree reads and %d listings", differences, w.treeReads.Load(), w.listings.Load())
				}
				if got := w.readFile(t, fmt.Sprintf("pkg%03d/.gitignore", test.dirs-1)); got != "*.o\n" || w.base.reads != 0 {
					t.Fatalf("left-out file = %q after %d provider reads", got, w.base.reads)
				}
			} else {
				w.requireRejected(t, test.reason)
			}
			if w.treeReads.Load() != test.treeReads || w.listings.Load() > 1 {
				t.Fatalf("verification made %d tree reads and %d listings, want %d and at most one", w.treeReads.Load(), w.listings.Load(), test.treeReads)
			}
		})
	}
}

// A listing of the whole tree is trusted no further than a single tree
// object: only for the entries that hash to an ID that a trusted tree names.
func TestRecursiveListingIsTrustedOnlyByHash(t *testing.T) {
	committed := map[string]gitFile{"a/.gitignore": {data: "*.o\n"}, "a/main.c": {data: "int main;\n"}, "b/x": {data: "x\n"}}
	archived := without(committed, func(name string) bool { return name == "a/.gitignore" })
	forged := maps(committed, "a/.gitignore", gitFile{data: "forged\n"})
	forgery := gitTree(forged)
	listing := func(change func([]snapshot.TreeEntry) []snapshot.TreeEntry) func(*snapshot.Archive) {
		return func(archive *snapshot.Archive) {
			honest := archive.ReadTreeRecursive
			blobs := archive.ReadBlob
			archive.ReadTreeRecursive = func(ctx context.Context, id string) ([]snapshot.TreeEntry, error) {
				entries, err := honest(ctx, id)
				return change(entries), err
			}
			// The provider would serve the forged content, if asked for it.
			archive.ReadBlob = func(ctx context.Context, id string) ([]byte, error) {
				if data, ok := forgery.blobs[id]; ok {
					return data, nil
				}
				return blobs(ctx, id)
			}
		}
	}
	for _, test := range []struct {
		name      string
		change    func([]snapshot.TreeEntry) []snapshot.TreeEntry
		treeReads int64
	}{
		{"honest", func(entries []snapshot.TreeEntry) []snapshot.TreeEntry { return entries }, 0},
		// The directory a no longer hashes to the ID that the root names.
		{"another blob", func(entries []snapshot.TreeEntry) []snapshot.TreeEntry {
			entries[1].ID = forgery.ids["a/.gitignore"]
			return entries
		}, 1},
		{"a file hidden", func(entries []snapshot.TreeEntry) []snapshot.TreeEntry {
			return slices.Delete(entries, 1, 2)
		}, 1},
		{"a file added", func(entries []snapshot.TreeEntry) []snapshot.TreeEntry {
			return append(entries, snapshot.TreeEntry{Name: "a/added", Mode: "100644", ID: forgery.ids["a/.gitignore"]})
		}, 1},
		// Every tree of the listing hashes to its ID, but the root tree
		// that it adds up to is not the commit's.
		{"another commit's tree", func([]snapshot.TreeEntry) []snapshot.TreeEntry {
			return forgery.list("", forgery.root)
		}, 2},
		{"nothing", func([]snapshot.TreeEntry) []snapshot.TreeEntry { return nil }, 2},
		// The listing names no entries for the root, so the root is read.
		// The entries that it gives for ../a hash to the ID that the root
		// then names for a, and a tree object is trusted for its ID, not
		// for where the listing put it.
		{"unsafe paths", func(entries []snapshot.TreeEntry) []snapshot.TreeEntry {
			for i := range entries {
				entries[i].Name = "../" + entries[i].Name
			}
			return entries
		}, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := gitTree(committed).list("", gitTree(committed).root)[1].Name; got != "a/.gitignore" {
				t.Fatalf("second entry of the listing is %s", got)
			}
			w := newWorld(t, committed, archived, worldOptions{adjust: listing(test.change)})
			w.requireAccepted(t)
			if w.treeReads.Load() != test.treeReads || w.listings.Load() != 1 {
				t.Fatalf("verification made %d tree reads and %d listings, want %d and one", w.treeReads.Load(), w.listings.Load(), test.treeReads)
			}
			want := []scm.Entry{{Name: ".gitignore", Mode: 0o644}, {Name: "main.c", Mode: 0o644}}
			if got := w.readDir(t, "a"); !slices.Equal(got, want) {
				t.Fatalf("directory = %v, want %v", got, want)
			}
			if got := w.readFile(t, "a/.gitignore"); got != "*.o\n" || w.base.reads != 0 {
				t.Fatalf("left-out file = %q after %d provider reads", got, w.base.reads)
			}
			if _, err := w.provider.ReadFile(context.Background(), "repo", w.pin, "a/added"); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("ReadFile(a/added) error = %v, want not exist", err)
			}
		})
		t.Run(test.name+" without a tree reader", func(t *testing.T) {
			w := newWorld(t, committed, archived, worldOptions{adjust: func(archive *snapshot.Archive) {
				listing(test.change)(archive)
				archive.ReadTree = nil
			}})
			if test.treeReads == 0 {
				w.requireAccepted(t)
				return
			}
			w.requireRejected(t, "lacks tree")
		})
	}
}

func maps(files map[string]gitFile, name string, file gitFile) map[string]gitFile {
	changed := without(files, func(string) bool { return false })
	changed[name] = file
	return changed
}

// A file that the archive left out is read by the blob ID that the verified
// tree gives for it, and only content that hashes to that ID is served.
func TestLeftOutFilesAreReadByBlobID(t *testing.T) {
	committed := map[string]gitFile{".gitignore": {data: "*.o\n"}, "main.c": {data: "int main;\n"}, "run": {data: "#!/bin/sh\n", mode: "100755"}, "link": {data: "main.c", mode: "120000"}}
	archived := map[string]gitFile{"main.c": committed["main.c"]}
	listed := []scm.Entry{{Name: ".gitignore", Mode: 0o644}, {Name: "link", Mode: fs.ModeSymlink | 0o777}, {Name: "main.c", Mode: 0o644}, {Name: "run", Mode: 0o755}}
	t.Run("verified", func(t *testing.T) {
		w := newWorld(t, committed, archived, worldOptions{})
		if differences := w.requireAccepted(t); differences.OnDemand != 3 {
			t.Fatalf("differences = %+v", differences)
		}
		if got := w.readDir(t, ""); !slices.Equal(got, listed) {
			t.Fatalf("root = %v, want %v", got, listed)
		}
		for range 2 {
			if a, b, c := w.readFile(t, ".gitignore"), w.readFile(t, "run"), w.readFile(t, "link"); a != "*.o\n" || b != "#!/bin/sh\n" || c != "main.c" {
				t.Fatalf("left-out files = %q, %q, %q", a, b, c)
			}
		}
		// One request a file, the first time.
		if w.blobReads.Load() != 3 || w.base.reads != 0 {
			t.Fatalf("%d blob requests and %d provider reads", w.blobReads.Load(), w.base.reads)
		}
	})
	t.Run("other content", func(t *testing.T) {
		failed := errors.New("blob lookup failed")
		var fail error
		w := newWorld(t, committed, archived, worldOptions{adjust: func(archive *snapshot.Archive) {
			archive.ReadBlob = func(context.Context, string) ([]byte, error) { return []byte("forged\n"), fail }
		}})
		w.requireAccepted(t)
		if data, err := w.provider.ReadFile(context.Background(), "repo", w.pin, ".gitignore"); err == nil || !strings.Contains(err.Error(), "does not hash to it") {
			t.Fatalf("ReadFile = %q, %v, want content that does not hash to its blob ID refused", data, err)
		}
		fail = failed
		if data, err := w.provider.ReadFile(context.Background(), "repo", w.pin, ".gitignore"); !errors.Is(err, failed) {
			t.Fatalf("ReadFile = %q, %v, want the lookup's error", data, err)
		}
		if w.base.reads != 0 {
			t.Fatalf("%d provider reads", w.base.reads)
		}
	})
	t.Run("without a blob reader", func(t *testing.T) {
		w := newWorld(t, committed, archived, worldOptions{adjust: func(archive *snapshot.Archive) { archive.ReadBlob = nil }})
		w.requireAccepted(t)
		if got := w.readDir(t, ""); !slices.Equal(got, listed) {
			t.Fatalf("root = %v, want %v", got, listed)
		}
		if got := w.readFile(t, ".gitignore"); got != "*.o\n" || w.base.reads != 1 {
			t.Fatalf("left-out file = %q after %d provider reads", got, w.base.reads)
		}
	})
	t.Run("blobs kept within the limits", func(t *testing.T) {
		committed := map[string]gitFile{"m": {data: "x\n"}, "big": {data: strings.Repeat("b", 20)}, "small": {data: "s\n"}}
		archived := map[string]gitFile{"m": committed["m"]}
		for _, test := range []struct {
			name   string
			limits snapshot.Config
		}{
			// Beside the archive, the cache has room for small but not big.
			{"cache", snapshot.Config{MaxCacheBytes: cacheBytes(2, "m", "big", "small") + 10}},
			{"entry", snapshot.Config{MaxEntryBytes: 10}},
		} {
			t.Run(test.name, func(t *testing.T) {
				w := newWorld(t, committed, archived, worldOptions{limits: test.limits})
				w.requireAccepted(t)
				for range 2 {
					if a, b := w.readFile(t, "big"), w.readFile(t, "small"); a != committed["big"].data || b != "s\n" {
						t.Fatalf("left-out files = %q, %q", a, b)
					}
				}
				// big is read each time and small once.
				if w.blobReads.Load() != 3 || w.base.reads != 0 {
					t.Fatalf("%d blob requests and %d provider reads", w.blobReads.Load(), w.base.reads)
				}
				if got := w.readFile(t, "m"); got != "x\n" || w.base.reads != 0 {
					t.Fatalf("archived file = %q after %d provider reads", got, w.base.reads)
				}
			})
		}
	})
}

// Entries come from three sources: a subtree that verified as archived,
// files corrected during reconciliation, and directories omitted entirely.
func TestArchiveTreeLookups(t *testing.T) {
	committed := map[string]gitFile{
		"src/run": {data: "run\n", mode: "100755"}, "src.c": {data: "src\n"},
		"version": {data: "$Format:%H$"}, "docs/a.md": {data: "a\n"},
	}
	archived := without(committed, func(name string) bool { return name == "docs/a.md" })
	archived["version"] = gitFile{data: "expanded"}
	w := newWorld(t, committed, archived, worldOptions{})
	w.requireAccepted(t)
	for _, dir := range []string{"", "src", "docs"} {
		tree, err := scm.ListTree(t.Context(), w.provider, "repo", w.pin, dir)
		if err != nil || !slices.Equal(scm.DirEntries(tree), w.readDir(t, dir)) {
			t.Fatalf("ListTree(%q) = %v, %v", dir, tree, err)
		}
		for i, entry := range tree {
			name := path.Join(dir, entry.Name)
			if entry.OID == "" || entry.OID != w.objects.ids[name] {
				t.Fatalf("ID for %q = %q, want %q", name, entry.OID, w.objects.ids[name])
			}
			tree[i] = scm.TreeEntry{} // listing mutations must not affect the index
			child, found, err := scm.LookupEntry(t.Context(), w.provider, "repo", w.pin, dir, entry.Name)
			if err != nil || !found || child.Name != entry.Name || child.Mode != entry.Mode {
				t.Fatalf("LookupEntry(%q) = %v, %v, %v", name, child, found, err)
			}
			got, found, err := scm.LookupTreeEntry(t.Context(), w.provider, "repo", w.pin, dir, entry.Name)
			if err != nil || !found || got != entry {
				t.Fatalf("LookupTreeEntry(%q) = %v, %v, %v", name, got, found, err)
			}
		}
		if _, found, err := scm.LookupEntry(t.Context(), w.provider, "repo", w.pin, dir, "missing"); err != nil || found {
			t.Fatalf("missing entry in %q: found %v, error %v", dir, found, err)
		}
	}
	if w.base.reads != 0 || w.blobReads.Load() != 0 {
		t.Fatalf("%d provider reads, %d blob reads", w.base.reads, w.blobReads.Load())
	}
}

// A directory that the archive left out is listed from the verified tree,
// and its files are read by blob ID, if the provider listed the whole tree.
// Otherwise it is read through the wrapped provider, at no cost until then.
func TestLeftOutDirectories(t *testing.T) {
	committed := map[string]gitFile{
		"src/x.c": {data: "int x;\n"}, "docs/a.md": {data: "a\n"}, "docs/deep/b.md": {data: "b\n"},
		"docs/link": {data: "a.md", mode: "120000"}, "docs/mod": {data: strings.Repeat("7", 40), mode: "160000"},
	}
	archived := without(committed, func(name string) bool { return strings.HasPrefix(name, "docs/") })
	listedBytes := cacheBytes(len("int x;\n"), "src", "src/x.c", "docs", "docs/a.md", "docs/deep", "docs/deep/b.md", "docs/link", "docs/mod")
	docs := []scm.Entry{{Name: "a.md", Mode: 0o644}, {Name: "deep", Mode: fs.ModeDir | 0o755}, {Name: "link", Mode: fs.ModeSymlink | 0o777}, {Name: "mod", Mode: fs.ModeIrregular}}
	t.Run("listed", func(t *testing.T) {
		w := newWorld(t, committed, archived, worldOptions{})
		// The three files: a submodule and a directory are not read.
		if differences := w.requireAccepted(t); differences.OnDemand != 3 || differences.TreeRequests != 1 {
			t.Fatalf("differences = %+v", differences)
		}
		if got := w.readDir(t, "docs"); !slices.Equal(got, docs) {
			t.Fatalf("docs = %v, want %v", got, docs)
		}
		if got := w.readDir(t, "docs/deep"); !slices.Equal(got, []scm.Entry{{Name: "b.md", Mode: 0o644}}) {
			t.Fatalf("docs/deep = %v", got)
		}
		if a, b := w.readFile(t, "docs/deep/b.md"), w.readFile(t, "docs/link"); a != "b\n" || b != "a.md" {
			t.Fatalf("left-out files = %q, %q", a, b)
		}
		for _, name := range []string{"docs/missing", "docs/deep/missing", "docs/mod/file", "docs/a.md/file"} {
			if _, err := w.provider.ReadFile(context.Background(), "repo", w.pin, name); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("ReadFile(%s) error = %v, want not exist", name, err)
			}
		}
		if _, err := w.provider.ReadDir(context.Background(), "repo", w.pin, "docs/mod"); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("ReadDir(docs/mod) error = %v, want not exist", err)
		}
		if w.blobReads.Load() != 2 || w.base.reads != 0 || w.treeReads.Load() != 0 {
			t.Fatalf("%d blob requests, %d provider reads and %d tree reads", w.blobReads.Load(), w.base.reads, w.treeReads.Load())
		}
	})
	for _, test := range []struct {
		name    string
		options worldOptions
	}{
		// Only the root tree was read to verify the archive.
		{"not listed", worldOptions{adjust: onlyReadTree}},
		// The archive has two entries and docs is a third. The five
		// entries below docs do not fit, or their bytes less one.
		{"over the entry limit", worldOptions{limits: snapshot.Config{MaxEntries: 7}}},
		{"over the cache limit", worldOptions{limits: snapshot.Config{MaxCacheBytes: listedBytes - 1}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := newWorld(t, committed, archived, test.options)
			if differences := w.requireAccepted(t); differences.OnDemand != 1 || differences.TreeRequests != 1 {
				t.Fatalf("differences = %+v", differences)
			}
			if got := w.readFile(t, "src/x.c"); got != "int x;\n" || w.base.reads != 0 {
				t.Fatalf("archived file = %q after %d provider reads", got, w.base.reads)
			}
			if got := w.readFile(t, "docs/deep/b.md"); got != "b\n" || w.base.reads != 1 || w.blobReads.Load() != 0 {
				t.Fatalf("left-out file = %q after %d provider reads and %d blob requests", got, w.base.reads, w.blobReads.Load())
			}
			if entry, ok, err := scm.LookupEntry(t.Context(), w.provider, "repo", w.pin, "docs/deep", "b.md"); err != nil || !ok || entry.Name != "b.md" || w.base.reads != 2 {
				t.Fatalf("left-out entry = %v, %v, %v after %d provider reads", entry, ok, err, w.base.reads)
			}
			if tree, err := scm.ListTree(t.Context(), w.provider, "repo", w.pin, "docs/deep"); err != nil || len(tree) != 1 || tree[0].Name != "b.md" || w.base.reads != 3 {
				t.Fatalf("left-out listing = %v, %v after %d provider reads", tree, err, w.base.reads)
			}
			if entry, ok, err := scm.LookupTreeEntry(t.Context(), w.provider, "repo", w.pin, "docs/deep", "b.md"); err != nil || !ok || entry.Name != "b.md" || w.base.reads != 4 {
				t.Fatalf("left-out tree entry = %v, %v, %v after %d provider reads", entry, ok, err, w.base.reads)
			}
		})
	}
	// One entry more, or its bytes, and the directory is listed.
	for _, limits := range []snapshot.Config{{MaxEntries: 8}, {MaxCacheBytes: listedBytes}} {
		w := newWorld(t, committed, archived, worldOptions{limits: limits})
		if differences := w.requireAccepted(t); differences.OnDemand != 3 {
			t.Fatalf("differences within %+v = %+v", limits, differences)
		}
	}
}

// An archive may hold paths of up to 128 components, and so may the
// listing of a directory that it left out.
func TestLeftOutDirectoriesAreListedToTheArchiveDepth(t *testing.T) {
	for _, test := range []struct {
		components int
		listed     bool
	}{{128, true}, {129, false}} {
		deep := strings.Repeat("d/", test.components-1) + "f"
		committed := map[string]gitFile{"keep": {data: "keep\n"}, deep: {data: "deep\n"}}
		w := newWorld(t, committed, map[string]gitFile{"keep": committed["keep"]}, worldOptions{})
		w.requireAccepted(t)
		if got := w.readFile(t, deep); got != "deep\n" {
			t.Fatalf("left-out file = %q", got)
		}
		if listed := w.blobReads.Load() == 1 && w.base.reads == 0; listed != test.listed {
			t.Fatalf("a path of %d components cost %d blob requests and %d provider reads", test.components, w.blobReads.Load(), w.base.reads)
		}
	}
}

// A tree can name one subtree many times at each of many levels, and so
// hold more paths than could ever be listed. Measuring a directory that the
// archive left out stops at the entry limit.
func TestLeftOutTreeBombIsNotExpanded(t *testing.T) {
	const levels, width = 24, 16
	blob := gitID("blob", []byte("x\n"))
	trees := make(map[string][]snapshot.TreeEntry)
	level := make([]string, levels+1)
	level[levels] = blob
	for i := levels - 1; i >= 0; i-- {
		mode := "040000"
		if i == levels-1 {
			mode = "100644"
		}
		var entries []snapshot.TreeEntry
		for j := range width {
			entries = append(entries, snapshot.TreeEntry{Name: fmt.Sprintf("%02d", j), Mode: mode, ID: level[i+1]})
		}
		level[i] = gitTreeID(entries)
		trees[level[i]] = entries
	}
	keep := gitID("blob", []byte("keep\n"))
	root := []snapshot.TreeEntry{{Name: "bomb", Mode: "040000", ID: level[0]}, {Name: "keep", Mode: "100644", ID: keep}}
	rootID := gitTreeID(root)
	// The listing holds each level once, along the first path.
	flat := slices.Clone(root)
	dir := "bomb"
	for i := range levels {
		for _, entry := range trees[level[i]] {
			flat = append(flat, snapshot.TreeEntry{Name: dir + "/" + entry.Name, Mode: entry.Mode, ID: entry.ID})
		}
		dir += "/00"
	}
	w := newWorld(t, map[string]gitFile{"keep": {data: "keep\n"}}, map[string]gitFile{"keep": {data: "keep\n"}}, worldOptions{adjust: func(archive *snapshot.Archive) {
		archive.TreeID = rootID
		archive.ReadTreeRecursive = func(context.Context, string) ([]snapshot.TreeEntry, error) { return slices.Clone(flat), nil }
		archive.ReadTree = nil
	}})
	done := make(chan error, 1)
	go func() {
		done <- w.provider.(scm.SearchPreparer).PrepareSearch(context.Background(), "repo", w.pin)
	}()
	select {
	case err := <-done:
		// The whole directory is read through the wrapped provider.
		if err != nil || len(w.rejections) != 0 || len(w.accepted) != 1 || w.accepted[0].OnDemand != 1 {
			t.Fatalf("PrepareSearch = %v, rejections = %v, accepted = %+v", err, w.rejections, w.accepted)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("measuring a tree bomb did not stop at the limits")
	}
	if got := w.readFile(t, "keep"); got != "keep\n" || w.base.reads != 0 {
		t.Fatalf("archived file = %q after %d provider reads", got, w.base.reads)
	}
}

// An archived file whose bytes are not the commit's blob, as the
// export-subst, eol and ident attributes cause, is never served. The file is
// read by its blob ID instead, and the rest of the archive is used.
func TestRewrittenFilesAreServedFromTheirBlobs(t *testing.T) {
	committed := map[string]gitFile{
		"a.c": {data: "int a;\n"}, "sub/version.txt": {data: "$Format:%H$\n"}, "win.bat": {data: "echo\n", mode: "100755"},
	}
	archived := maps(maps(committed, "sub/version.txt", gitFile{data: "0123abcd\n"}), "win.bat", gitFile{data: "echo\r\n", mode: "100755"})
	listed := []scm.Entry{{Name: "a.c", Mode: 0o644}, {Name: "sub", Mode: fs.ModeDir | 0o755}, {Name: "win.bat", Mode: 0o755}}
	t.Run("verified", func(t *testing.T) {
		w := newWorld(t, committed, archived, worldOptions{})
		differences := w.requireAccepted(t)
		if differences.OnDemand != 2 || !slices.Equal(differences.Rewritten, []string{"sub/version.txt", "win.bat"}) {
			t.Fatalf("differences = %+v", differences)
		}
		if got := w.readDir(t, ""); !slices.Equal(got, listed) {
			t.Fatalf("root = %v, want %v", got, listed)
		}
		for range 2 {
			if a, b, c := w.readFile(t, "sub/version.txt"), w.readFile(t, "win.bat"), w.readFile(t, "a.c"); a != "$Format:%H$\n" || b != "echo\n" || c != "int a;\n" {
				t.Fatalf("files = %q, %q, %q", a, b, c)
			}
		}
		if w.blobReads.Load() != 2 || w.base.reads != 0 {
			t.Fatalf("%d blob requests and %d provider reads", w.blobReads.Load(), w.base.reads)
		}
	})
	t.Run("other content", func(t *testing.T) {
		w := newWorld(t, committed, archived, worldOptions{adjust: func(archive *snapshot.Archive) {
			archive.ReadBlob = func(context.Context, string) ([]byte, error) { return []byte("echo\r\n"), nil }
		}})
		w.requireAccepted(t)
		if data, err := w.provider.ReadFile(context.Background(), "repo", w.pin, "win.bat"); err == nil || !strings.Contains(err.Error(), "does not hash to it") {
			t.Fatalf("ReadFile = %q, %v, want content that does not hash to its blob ID refused", data, err)
		}
	})
	t.Run("without a blob reader", func(t *testing.T) {
		w := newWorld(t, committed, archived, worldOptions{adjust: func(archive *snapshot.Archive) { archive.ReadBlob = nil }})
		w.requireAccepted(t)
		if got := w.readFile(t, "win.bat"); got != "echo\n" || w.base.reads != 1 {
			t.Fatalf("rewritten file = %q after %d provider reads", got, w.base.reads)
		}
	})
	t.Run("the archive's bytes leave the cache", func(t *testing.T) {
		// The cache has room for the archive and no more.
		big := strings.Repeat("x", 4000)
		committed := map[string]gitFile{"a.c": {data: "int a;\n"}, "big": {data: big}}
		limits := snapshot.Config{MaxCacheBytes: cacheBytes(len("int a;\n")+len(big), "a.c", "big")}
		w := newWorld(t, committed, maps(committed, "big", gitFile{data: strings.ToUpper(big)}), worldOptions{limits: limits})
		w.requireAccepted(t)
		// The blob is kept in the room of the bytes that were dropped.
		for range 2 {
			if got := w.readFile(t, "big"); got != big {
				t.Fatal("rewritten file is not its blob")
			}
		}
		if got := w.readFile(t, "a.c"); got != "int a;\n" || w.blobReads.Load() != 1 || w.base.reads != 0 {
			t.Fatalf("archived file = %q after %d blob requests and %d provider reads", got, w.blobReads.Load(), w.base.reads)
		}
	})
}

// An archive that differs from the commit's blobs in many files, or in a
// symbolic link, which no attribute rewrites, is rejected as a whole.
func TestBroadlyRewrittenArchivesAreRejected(t *testing.T) {
	build := func(n int) (committed, archived map[string]gitFile) {
		committed, archived = make(map[string]gitFile), make(map[string]gitFile)
		for i := range n {
			name := fmt.Sprintf("f%03d", i)
			committed[name], archived[name] = gitFile{data: "text\n"}, gitFile{data: "text\r\n"}
		}
		return committed, archived
	}
	committed, archived := build(256)
	w := newWorld(t, committed, archived, worldOptions{})
	if differences := w.requireAccepted(t); len(differences.Rewritten) != 256 || differences.OnDemand != 256 {
		t.Fatalf("differences = %+v", differences)
	}
	committed, archived = build(257)
	w = newWorld(t, committed, archived, worldOptions{})
	w.requireRejected(t, `more than 256 archived files differ from their blobs in the commit's tree, such as ["f000" "f001" "f002"]`)
	if got := w.readFile(t, "f000"); got != "text\n" || w.base.reads != 1 {
		t.Fatalf("fallback = %q after %d provider reads", got, w.base.reads)
	}

	committed = map[string]gitFile{"link": {data: "target", mode: "120000"}, "target": {data: "x\n"}}
	w = newWorld(t, committed, maps(committed, "link", gitFile{data: "/etc/passwd", mode: "120000"}), worldOptions{})
	w.requireRejected(t, `symbolic link "link" differs from blob`)
}

// Git can store a tree object that names an entry twice, and its listing
// hashes to its ID. Such a tree has no single workspace, so its archive is
// rejected.
func TestTreeWithDuplicateEntriesIsRejected(t *testing.T) {
	files := map[string]gitFile{"a": {data: "one\n"}, "b": {data: "b\n"}}
	twice := []snapshot.TreeEntry{
		{Name: "a", Mode: "100644", ID: gitID("blob", []byte("one\n"))},
		{Name: "a", Mode: "100644", ID: gitID("blob", []byte("two\n"))},
		{Name: "b", Mode: "100644", ID: gitID("blob", []byte("b\n"))},
	}
	root := gitTreeID(twice)
	for name, adjust := range map[string]func(*snapshot.Archive){
		"listing": func(archive *snapshot.Archive) {
			archive.ReadTreeRecursive = func(context.Context, string) ([]snapshot.TreeEntry, error) { return slices.Clone(twice), nil }
			archive.ReadTree = nil
		},
		"tree object": func(archive *snapshot.Archive) {
			archive.ReadTree = func(context.Context, string) ([]snapshot.TreeEntry, error) { return slices.Clone(twice), nil }
			archive.ReadTreeRecursive = nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, files, files, worldOptions{adjust: func(archive *snapshot.Archive) {
				archive.TreeID = root
				adjust(archive)
			}})
			w.prepare(t)
			if len(w.rejections) != 1 || len(w.accepted) != 0 {
				t.Fatalf("rejections = %v, accepted = %+v", w.rejections, w.accepted)
			}
			if got := w.readFile(t, "a"); got != "one\n" || w.base.reads != 1 {
				t.Fatalf("fallback = %q after %d provider reads", got, w.base.reads)
			}
		})
	}
}

// A tree entry lists with the mode that the GitHub adapter gives it. Mode
// 100664, which old repositories hold, is neither a directory nor a regular
// file there.
func TestLegacyModeListsAsTheAdaptersListIt(t *testing.T) {
	committed := map[string]gitFile{"legacy": {data: "a\n", mode: "100664"}, "plain": {data: "a\n"}}
	for _, archived := range []map[string]gitFile{committed, without(committed, func(name string) bool { return name == "legacy" })} {
		w := newWorld(t, committed, archived, worldOptions{})
		if w.objects.root != legacyTree {
			t.Fatalf("tree = %s", w.objects.root)
		}
		w.requireAccepted(t)
		want := []scm.Entry{{Name: "legacy", Mode: fs.ModeIrregular}, {Name: "plain", Mode: 0o644}}
		if got := w.readDir(t, ""); !slices.Equal(got, want) {
			t.Fatalf("root = %v, want %v", got, want)
		}
		// The adapters read the blob of such an entry when asked.
		if got := w.readFile(t, "legacy"); got != "a\n" || w.base.reads != 0 {
			t.Fatalf("legacy file = %q after %d provider reads", got, w.base.reads)
		}
	}
	// It is a file, so the archive may not hold a directory for it.
	w := newWorld(t, committed, map[string]gitFile{"legacy/x": {data: "a\n"}, "plain": {data: "a\n"}}, worldOptions{})
	w.requireRejected(t, `"legacy" has another type or mode`)
}

// Git sorts a directory as its name with a slash, so src follows src-old
// and src.c. Both the archive's trees and the provider's listings hash to
// their IDs only in that order.
func TestDirectoriesSortAsGitSortsThem(t *testing.T) {
	committed := map[string]gitFile{".gitignore": {data: "*.o\n"}, "src/main.c": {data: "int main;\n"}, "src-old": {data: "old\n"}, "src.c": {data: "c\n"}}
	t.Run("archive", func(t *testing.T) {
		w := newWorld(t, committed, committed, worldOptions{})
		if w.objects.root != sortedTree {
			t.Fatalf("tree = %s", w.objects.root)
		}
		w.prepare(t)
		if len(w.rejections) != 0 || len(w.accepted) != 0 || w.listings.Load() != 0 || w.treeReads.Load() != 0 {
			t.Fatalf("rejections = %v, accepted = %v after %d listings and %d tree reads, want a match without requests",
				w.rejections, w.accepted, w.listings.Load(), w.treeReads.Load())
		}
		if got := w.readFile(t, "src/main.c"); got != "int main;\n" || w.base.reads != 0 {
			t.Fatalf("archived file = %q after %d provider reads", got, w.base.reads)
		}
	})
	archived := without(committed, func(name string) bool { return name == ".gitignore" })
	for name, adjust := range map[string]func(*snapshot.Archive){"listing": nil, "tree object": onlyReadTree} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, committed, archived, worldOptions{adjust: adjust})
			if differences := w.requireAccepted(t); differences.TreeRequests != 1 {
				t.Fatalf("differences = %+v", differences)
			}
			want := []scm.Entry{{Name: ".gitignore", Mode: 0o644}, {Name: "src", Mode: fs.ModeDir | 0o755}, {Name: "src-old", Mode: 0o644}, {Name: "src.c", Mode: 0o644}}
			if got := w.readDir(t, ""); !slices.Equal(got, want) {
				t.Fatalf("root = %v, want %v", got, want)
			}
		})
	}
}
