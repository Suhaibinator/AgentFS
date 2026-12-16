package snapshot_test

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/snapshot"
)

// gitFile is a path of a test commit: a regular file unless mode says
// otherwise. A submodule (mode 160000) has its commit ID as data.
type gitFile struct {
	data string
	mode string
}

// gitObjects are the tree and blob objects of a test commit, with the IDs
// that Git gives them. TestFixtureTreesAreGitTrees checks them against IDs
// that git itself printed.
type gitObjects struct {
	root  string
	trees map[string][]snapshot.TreeEntry
	blobs map[string][]byte
	// flat lists the whole tree by path in Git's order, as the answer to a
	// recursive tree request.
	flat []snapshot.TreeEntry
	ids  map[string]string // the object ID at each path
}

func gitID(kind string, data []byte) string {
	h := sha1.New()
	fmt.Fprintf(h, "%s %d\x00", kind, len(data))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

func gitTree(files map[string]gitFile) *gitObjects {
	objects := &gitObjects{trees: make(map[string][]snapshot.TreeEntry), blobs: make(map[string][]byte), ids: make(map[string]string)}
	objects.root = objects.build("", files)
	return objects
}

func (o *gitObjects) build(dir string, files map[string]gitFile) string {
	type child struct{ entry snapshot.TreeEntry }
	children := make(map[string]child)
	for name, file := range files {
		rest, ok := name, dir == ""
		if !ok {
			rest, ok = strings.CutPrefix(name, dir+"/")
		}
		if !ok {
			continue
		}
		base, _, nested := strings.Cut(rest, "/")
		if _, done := children[base]; done {
			continue
		}
		full := path.Join(dir, base)
		switch {
		case nested:
			// GitHub writes a tree's mode with a leading zero.
			children[base] = child{snapshot.TreeEntry{Name: base, Mode: "040000", ID: o.build(full, files)}}
		case file.mode == "160000":
			children[base] = child{snapshot.TreeEntry{Name: base, Mode: file.mode, ID: file.data}}
		default:
			mode := file.mode
			if mode == "" {
				mode = "100644"
			}
			id := gitID("blob", []byte(file.data))
			o.blobs[id] = []byte(file.data)
			children[base] = child{snapshot.TreeEntry{Name: base, Mode: mode, ID: id}}
		}
		o.ids[full] = children[base].entry.ID
	}
	entries := make([]snapshot.TreeEntry, 0, len(children))
	for _, c := range children {
		entries = append(entries, c.entry)
	}
	id := gitTreeID(entries)
	o.trees[id] = entries
	return id
}

// gitTreeID sorts entries as Git does and returns the ID of their tree
// object.
func gitTreeID(entries []snapshot.TreeEntry) string {
	sortName := func(entry snapshot.TreeEntry) string {
		if entry.Mode == "040000" {
			return entry.Name + "/"
		}
		return entry.Name
	}
	sort.Slice(entries, func(i, j int) bool { return sortName(entries[i]) < sortName(entries[j]) })
	var data []byte
	for _, entry := range entries {
		id, _ := hex.DecodeString(entry.ID)
		data = append(data, strings.TrimLeft(entry.Mode, "0")+" "+entry.Name+"\x00"...)
		data = append(data, id...)
	}
	return gitID("tree", data)
}

// list returns the recursive listing of the tree id at dir.
func (o *gitObjects) list(dir, id string) []snapshot.TreeEntry {
	var flat []snapshot.TreeEntry
	for _, entry := range o.trees[id] {
		full := path.Join(dir, entry.Name)
		flat = append(flat, snapshot.TreeEntry{Name: full, Mode: entry.Mode, ID: entry.ID})
		if entry.Mode == "040000" {
			flat = append(flat, o.list(full, entry.ID)...)
		}
	}
	return flat
}

// archiveOf is the archive that git archive writes for files: every file,
// and an empty directory for each submodule.
func archiveOf(t *testing.T, files map[string]gitFile) []byte {
	t.Helper()
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	entries := []archiveEntry{{"export/", "", tar.TypeDir, 0o775}}
	for _, name := range names {
		switch file := files[name]; file.mode {
		case "160000":
			entries = append(entries, archiveEntry{"export/" + name + "/", "", tar.TypeDir, 0o775})
		case "120000":
			entries = append(entries, archiveEntry{"export/" + name, file.data, tar.TypeSymlink, 0o777})
		case "100755":
			entries = append(entries, archiveEntry{"export/" + name, file.data, tar.TypeReg, 0o775})
		default:
			entries = append(entries, archiveEntry{"export/" + name, file.data, tar.TypeReg, 0o664})
		}
	}
	return archiveBytes(t, entries...)
}

// without returns files without the paths that leave reports.
func without(files map[string]gitFile, leave func(name string) bool) map[string]gitFile {
	kept := make(map[string]gitFile)
	for name, file := range files {
		if !leave(name) {
			kept[name] = file
		}
	}
	return kept
}

// world is a snapshot wrapper over a provider that holds the commit
// committed, with an archive that holds archived. It counts every request
// that the wrapper makes.
type world struct {
	provider scm.Provider
	objects  *gitObjects
	base     *countedProvider
	pin      string

	fetches, listings, treeReads, blobReads atomic.Int64
	rejections                              []error
	accepted                                []snapshot.Differences
}

type worldOptions struct {
	limits snapshot.Config
	// adjust changes the archive of each fetch, for example to take a
	// reader away or to make one lie.
	adjust func(*snapshot.Archive)
}

func newWorld(t *testing.T, committed, archived map[string]gitFile, options worldOptions) *world {
	t.Helper()
	w := &world{objects: gitTree(committed)}
	w.objects.flat = w.objects.list("", w.objects.root)
	seed := make(map[string][]byte)
	for name, file := range committed {
		if file.mode != "160000" {
			seed[name] = []byte(file.data)
		}
	}
	memory := scm.NewMemory()
	pin, err := memory.Seed("repo", "main", seed)
	if err != nil {
		t.Fatal(err)
	}
	if len(pin) != pinBytes {
		t.Fatalf("commit ID %s has %d bytes", pin, len(pin))
	}
	w.base, w.pin = &countedProvider{Provider: memory}, pin
	body := archiveOf(t, archived)
	config := options.limits
	config.Authorize = func(context.Context, string) error { return nil }
	config.Rejected = func(_, _ string, err error) { w.rejections = append(w.rejections, err) }
	config.Accepted = func(_, _ string, differences snapshot.Differences) { w.accepted = append(w.accepted, differences) }
	config.FetchArchive = func(context.Context, string, string) (snapshot.Archive, error) {
		w.fetches.Add(1)
		archive := snapshot.Archive{
			Body: io.NopCloser(bytes.NewReader(body)), TreeID: w.objects.root, StripTopLevel: true,
			ReadTree: func(_ context.Context, id string) ([]snapshot.TreeEntry, error) {
				w.treeReads.Add(1)
				entries, ok := w.objects.trees[id]
				if !ok {
					return nil, fs.ErrNotExist
				}
				return slices.Clone(entries), nil
			},
			ReadTreeRecursive: func(_ context.Context, id string) ([]snapshot.TreeEntry, error) {
				w.listings.Add(1)
				if id != w.objects.root {
					return nil, fs.ErrNotExist
				}
				return slices.Clone(w.objects.flat), nil
			},
			ReadBlob: func(_ context.Context, id string) ([]byte, error) {
				w.blobReads.Add(1)
				data, ok := w.objects.blobs[id]
				if !ok {
					return nil, fs.ErrNotExist
				}
				return bytes.Clone(data), nil
			},
		}
		if options.adjust != nil {
			options.adjust(&archive)
		}
		return archive, nil
	}
	w.provider = snapshot.New(w.base, config)
	return w
}

// pinBytes is the length of the commit IDs that scm.Memory assigns.
const pinBytes = 64

// cacheBytes is what the wrapper charges its cache for an archive of the
// repository "repo" with these entries and data bytes.
func cacheBytes(data int, entries ...string) int64 {
	size := 512 + len("repo") + pinBytes + data
	for _, name := range entries {
		size += 256 + 16 + 64 + len(name)
	}
	return int64(size)
}

func (w *world) prepare(t *testing.T) {
	t.Helper()
	if err := w.provider.(scm.SearchPreparer).PrepareSearch(context.Background(), "repo", w.pin); err != nil {
		t.Fatal(err)
	}
}

// requireAccepted prepares a search and requires that the archive was used.
func (w *world) requireAccepted(t *testing.T) snapshot.Differences {
	t.Helper()
	w.prepare(t)
	if len(w.rejections) != 0 || len(w.accepted) != 1 {
		t.Fatalf("rejections = %v, accepted = %v, want an accepted archive", w.rejections, w.accepted)
	}
	return w.accepted[0]
}

// requireRejected prepares a search and requires one rejection that
// mentions reason.
func (w *world) requireRejected(t *testing.T, reason string) {
	t.Helper()
	w.prepare(t)
	if len(w.rejections) != 1 || !strings.Contains(w.rejections[0].Error(), reason) || len(w.accepted) != 0 {
		t.Fatalf("rejections = %v, accepted = %v, want one rejection mentioning %q", w.rejections, w.accepted, reason)
	}
}

func (w *world) readFile(t *testing.T, name string) string {
	t.Helper()
	data, err := w.provider.ReadFile(context.Background(), "repo", w.pin, name)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", name, err)
	}
	return string(data)
}

func (w *world) readDir(t *testing.T, name string) []scm.Entry {
	t.Helper()
	entries, err := w.provider.ReadDir(context.Background(), "repo", w.pin, name)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", name, err)
	}
	return entries
}

// The fixtures' tree IDs are Git's: these are from git mktree and git
// commit, for trees where a directory sorts after the files that share its
// name as a prefix, and where a submodule sorts as a file.
func TestFixtureTreesAreGitTrees(t *testing.T) {
	sorted := gitTree(map[string]gitFile{
		".gitignore": {data: "*.o\n"}, "src/main.c": {data: "int main;\n"}, "src-old": {data: "old\n"}, "src.c": {data: "c\n"},
	})
	if sorted.root != sortedTree || sorted.ids["src"] != "4ef20d5480118c869d2797d357431785275bce55" {
		t.Fatalf("tree = %s with src %s", sorted.root, sorted.ids["src"])
	}
	submodules := gitTree(map[string]gitFile{
		"mod": {data: submoduleCommits["mod"], mode: "160000"}, "mod-a": {data: "a\n"}, "mod.b": {data: "b\n"},
		"vendor/lib": {data: submoduleCommits["vendor/lib"], mode: "160000"}, "vendor/readme": {data: "match pinned\n"},
	})
	if submodules.root != submoduleTree {
		t.Fatalf("tree with submodules = %s", submodules.root)
	}
	legacy := gitTree(map[string]gitFile{"legacy": {data: "a\n", mode: "100664"}, "plain": {data: "a\n"}})
	if legacy.root != legacyTree {
		t.Fatalf("tree with a legacy mode = %s", legacy.root)
	}
}

const (
	// sortedTree is the tree of .gitignore, src-old, src.c and src/main.c,
	// from git commit. Git sorts src as "src/", after src-old and src.c.
	sortedTree = "94281c07cba535c010db30a8beaa5ae625de5e22"
	// legacyTree is from git mktree with "100664 blob ... legacy" and
	// "100644 blob ... plain", both holding "a\n".
	legacyTree = "9edac773c9b700a475626d617988aa6c4583b204"
)
