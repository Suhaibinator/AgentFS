package snapshot_test

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/snapshot"
	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/vfs"
)

// The tree of submoduleArchive, from git mktree:
//
//	160000 commit 1234567890123456789012345678901234567890	mod
//	100644 blob   78981922613b2afb6025042ff6bd878ac1994e85	mod-a
//	100644 blob   61780798228d17af2d34fce4cfbdf35556832472	mod.b
//	040000 tree   74f80a738e1ca227106cc98359ac505c8f8a1c75	vendor
//	160000 commit abcdefabcdefabcdefabcdefabcdefabcdefabcd	vendor/lib
//	100644 blob   74ac2f9c50ffc22c918a26d8122028d710f98310	vendor/readme
//
// A gitlink sorts as a file does, so mod precedes mod-a and mod.b. Sorted
// as a directory it would follow them.
const submoduleTree = "23dd90626a52bd4279f9658883a9e6b2e2a153df"

var submoduleCommits = map[string]string{
	"mod":        "1234567890123456789012345678901234567890",
	"vendor/lib": "abcdefabcdefabcdefabcdefabcdefabcdefabcd",
}

// submoduleTrees are the tree objects of submoduleTree, as a provider's
// tree API returns them.
var submoduleTrees = map[string][]snapshot.TreeEntry{
	submoduleTree: {
		{Name: "mod", Mode: "160000", ID: submoduleCommits["mod"]},
		{Name: "mod-a", Mode: "100644", ID: "78981922613b2afb6025042ff6bd878ac1994e85"},
		{Name: "mod.b", Mode: "100644", ID: "61780798228d17af2d34fce4cfbdf35556832472"},
		{Name: "vendor", Mode: "040000", ID: "74f80a738e1ca227106cc98359ac505c8f8a1c75"},
	},
	"74f80a738e1ca227106cc98359ac505c8f8a1c75": {
		{Name: "lib", Mode: "160000", ID: submoduleCommits["vendor/lib"]},
		{Name: "readme", Mode: "100644", ID: "74ac2f9c50ffc22c918a26d8122028d710f98310"},
	},
}

// The entries of the archive that git archive writes for submoduleTree. It
// holds each submodule as an empty directory, as GitHub's tarballs do.
var (
	archivedRoot      = archiveEntry{"export/", "", tar.TypeDir, 0o775}
	archivedMod       = archiveEntry{"export/mod/", "", tar.TypeDir, 0o775}
	archivedModA      = archiveEntry{"export/mod-a", "a\n", tar.TypeReg, 0o664}
	archivedModB      = archiveEntry{"export/mod.b", "b\n", tar.TypeReg, 0o664}
	archivedVendor    = archiveEntry{"export/vendor/", "", tar.TypeDir, 0o775}
	archivedVendorLib = archiveEntry{"export/vendor/lib/", "", tar.TypeDir, 0o775}
	archivedReadme    = archiveEntry{"export/vendor/readme", "match pinned\n", tar.TypeReg, 0o664}
)

func submoduleArchive(t *testing.T, extra ...archiveEntry) []byte {
	return archiveBytes(t, append([]archiveEntry{
		archivedRoot, archivedMod, archivedModA, archivedModB, archivedVendor, archivedVendorLib, archivedReadme,
	}, extra...)...)
}

// gitlinkProvider is a provider whose repository has the submodules of
// submoduleTree, which scm.Memory cannot hold. It lists each as the remote
// providers do: an entry that is neither a directory nor a regular file.
type gitlinkProvider struct {
	scm.Provider
	reads int
}

func (p *gitlinkProvider) ReadDir(ctx context.Context, repo, commit, dir string) ([]scm.Entry, error) {
	p.reads++
	if _, ok := submoduleCommits[dir]; ok {
		return nil, fs.ErrNotExist
	}
	entries, err := p.Provider.ReadDir(ctx, repo, commit, dir)
	if err != nil {
		return nil, err
	}
	for name := range submoduleCommits {
		if parent, base := parentOf(name); parent == dir {
			entries = append(entries, scm.Entry{Name: base, Mode: fs.ModeIrregular})
		}
	}
	slices.SortFunc(entries, func(a, b scm.Entry) int { return strings.Compare(a.Name, b.Name) })
	return entries, nil
}

func (p *gitlinkProvider) ReadFile(ctx context.Context, repo, commit, name string) ([]byte, error) {
	p.reads++
	return p.Provider.ReadFile(ctx, repo, commit, name)
}

func parentOf(name string) (string, string) {
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		return name[:i], name[i+1:]
	}
	return "", name
}

func submoduleBase(t *testing.T) (*gitlinkProvider, string) {
	t.Helper()
	memory := scm.NewMemory()
	pin, err := memory.Seed("repo", "main", map[string][]byte{
		"mod-a": []byte("a\n"), "mod.b": []byte("b\n"), "vendor/readme": []byte("match pinned\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	return &gitlinkProvider{Provider: memory}, pin
}

func readTrees(trees map[string][]snapshot.TreeEntry, lookups *[]string) func(context.Context, string) ([]snapshot.TreeEntry, error) {
	return func(_ context.Context, id string) ([]snapshot.TreeEntry, error) {
		*lookups = append(*lookups, id)
		entries, ok := trees[id]
		if !ok {
			return nil, fs.ErrNotExist
		}
		return slices.Clone(entries), nil
	}
}

// An archive verifies against the commit's tree although it holds each
// submodule as an empty directory and leaves out export-ignore paths. The
// workspace then shows what the provider's own reads show.
func TestArchiveWithSubmodulesAndExportIgnoreIsUsed(t *testing.T) {
	ctx := context.Background()
	for _, test := range []struct {
		name    string
		archive []archiveEntry
		lookups int    // tree objects read to verify the archive
		reads   int    // provider reads that the whole listing and search need
		search  string // provider reads allowed for the search alone
	}{
		// git archive's output: both trees have a submodule.
		{"submodules as empty directories", []archiveEntry{archivedRoot, archivedMod, archivedModA, archivedModB, archivedVendor, archivedVendorLib, archivedReadme}, 2, 0, ""},
		{"submodules left out", []archiveEntry{archivedRoot, archivedModA, archivedModB, archivedVendor, archivedReadme}, 2, 0, ""},
		// "mod-a export-ignore": the file comes from the provider.
		{"a file left out", []archiveEntry{archivedRoot, archivedMod, archivedModB, archivedVendor, archivedVendorLib, archivedReadme}, 2, 1, "mod-a"},
		// "vendor/readme export-ignore": GitHub's tarballs keep the
		// directory, which is then empty or holds only its submodules.
		{"a directory emptied", []archiveEntry{archivedRoot, archivedMod, archivedModA, archivedModB, archivedVendor}, 2, 1, "vendor/readme"},
		// "vendor export-ignore": the directory comes from the provider,
		// and its tree is never read for verification.
		{"a directory left out", []archiveEntry{archivedRoot, archivedMod, archivedModA, archivedModB}, 1, 2, "vendor"},
	} {
		t.Run(test.name, func(t *testing.T) {
			base, pin := submoduleBase(t)
			var lookups []string
			var rejections []error
			provider := snapshot.New(base, snapshot.Config{
				Authorize: func(context.Context, string) error { return nil },
				FetchArchive: func(context.Context, string, string) (snapshot.Archive, error) {
					return snapshot.Archive{
						Body: io.NopCloser(bytes.NewReader(archiveBytes(t, test.archive...))), TreeID: submoduleTree, StripTopLevel: true,
						ReadTree: readTrees(submoduleTrees, &lookups),
					}, nil
				},
				Rejected: func(_, _ string, err error) { rejections = append(rejections, err) },
			})
			state := vfs.NewState()
			state.Mounts["/repo"] = vfs.Mount{Provider: "test", Repository: "repo", Commit: pin, Branch: "main"}
			workspace, err := vfs.Open(state, map[string]scm.Provider{"test": provider})
			if err != nil {
				t.Fatal(err)
			}
			run := func(command string) string {
				t.Helper()
				var out, stderr bytes.Buffer
				if code, err := shell.New().Run(ctx, workspace, command, &out, &stderr); err != nil || code != 0 || stderr.Len() != 0 {
					t.Fatalf("Run(%q) = %d, %v, stderr %q", command, code, err, stderr.String())
				}
				return out.String()
			}
			// The same listing with and without the archive.
			listing := "ls -l /repo /repo/vendor; find /repo | sort; cat /repo/mod-a /repo/vendor/readme; cd /repo && git status --short"
			before := run(listing)
			base.reads = 0
			if got, want := run("grep -rn match /repo"), "/repo/vendor/readme:1:match pinned\n"; got != want {
				t.Fatalf("grep = %q, want %q", got, want)
			}
			if len(rejections) != 0 {
				t.Fatalf("archive rejected: %v", rejections)
			}
			if len(lookups) != test.lookups {
				t.Fatalf("verification read %d trees, want %d: %v", len(lookups), test.lookups, lookups)
			}
			if after := run(listing); after != before {
				t.Fatalf("listing from the archive:\n%s\nfrom provider reads:\n%s", after, before)
			}
			for name := range submoduleCommits {
				parent, child := parentOf(name)
				entries, err := provider.ReadDir(ctx, "repo", pin, parent)
				if err != nil {
					t.Fatal(err)
				}
				i := slices.IndexFunc(entries, func(e scm.Entry) bool { return e.Name == child })
				if i < 0 || entries[i].Mode != fs.ModeIrregular {
					t.Fatalf("%s listed as %v, want one entry of mode %v", name, entries, fs.ModeIrregular)
				}
				if _, err := provider.ReadDir(ctx, "repo", pin, name); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("ReadDir(%s) error = %v, want not exist", name, err)
				}
				if _, err := provider.ReadFile(ctx, "repo", pin, name+"/file"); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("ReadFile(%s/file) error = %v, want not exist", name, err)
				}
			}
			if _, err := provider.ReadFile(ctx, "repo", pin, "missing"); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("ReadFile(missing) error = %v, want not exist", err)
			}
			// Only the paths the archive left out reach the provider.
			base.reads = 0
			run("grep -rn match /repo; cat /repo/mod-a /repo/mod.b")
			if test.search == "" && base.reads != 0 || test.search != "" && (base.reads == 0 || base.reads > 4) {
				t.Fatalf("%d provider reads, with %q left out of the archive", base.reads, test.search)
			}
		})
	}
}

// Verification stays strict. The provider's tree objects must hash to the
// IDs they were read by, and the archive may differ from them only by the
// paths it leaves out and by holding submodules as empty directories.
func TestArchiveVerificationStaysStrict(t *testing.T) {
	ctx := context.Background()
	failed := errors.New("lookup failed")
	honest := func(_ context.Context, id string) ([]snapshot.TreeEntry, error) {
		return slices.Clone(submoduleTrees[id]), nil
	}
	relisted := func(change func(id string, entries []snapshot.TreeEntry) []snapshot.TreeEntry) func(context.Context, string) ([]snapshot.TreeEntry, error) {
		return func(_ context.Context, id string) ([]snapshot.TreeEntry, error) {
			return change(id, slices.Clone(submoduleTrees[id])), nil
		}
	}
	for _, test := range []struct {
		name     string
		data     []byte
		readTree func(context.Context, string) ([]snapshot.TreeEntry, error)
		reason   string
	}{
		{"no tree reader", submoduleArchive(t), nil, "needs Archive.ReadTree"},
		{"listing with another submodule commit", submoduleArchive(t), relisted(func(_ string, entries []snapshot.TreeEntry) []snapshot.TreeEntry {
			entries[0].ID = strings.Repeat("9", 40)
			return entries
		}), "does not hash to it"},
		{"listing with an entry removed", submoduleArchive(t), relisted(func(_ string, entries []snapshot.TreeEntry) []snapshot.TreeEntry {
			return entries[1:]
		}), "does not hash to it"},
		{"listing of another tree", submoduleArchive(t), func(context.Context, string) ([]snapshot.TreeEntry, error) {
			return slices.Clone(submoduleTrees["74f80a738e1ca227106cc98359ac505c8f8a1c75"]), nil
		}, "does not hash to it"},
		{"listing with a malformed ID", submoduleArchive(t), relisted(func(_ string, entries []snapshot.TreeEntry) []snapshot.TreeEntry {
			entries[0].ID = "1234"
			return entries
		}), "invalid listing"},
		{"listing with an unsafe name", submoduleArchive(t), relisted(func(_ string, entries []snapshot.TreeEntry) []snapshot.TreeEntry {
			entries[0].Name = "../mod"
			return entries
		}), "invalid listing"},
		{"listing with an unknown mode", submoduleArchive(t), relisted(func(_ string, entries []snapshot.TreeEntry) []snapshot.TreeEntry {
			entries[1].Mode = "100600"
			return entries
		}), "invalid listing"},
		{"lookup error", submoduleArchive(t), func(context.Context, string) ([]snapshot.TreeEntry, error) { return nil, failed }, "lookup failed"},
		{"empty directory that is no submodule", submoduleArchive(t, archiveEntry{"export/vendor/extra/", "", tar.TypeDir, 0o775}), honest, `the archive has "vendor/extra", which the commit's tree does not`},
		{"added file", submoduleArchive(t, archiveEntry{"export/added", "x\n", tar.TypeReg, 0o664}), honest, `the archive has "added", which the commit's tree does not`},
		{"files in a submodule", submoduleArchive(t, archiveEntry{"export/mod/file", "x\n", tar.TypeReg, 0o664}), honest, `content at "mod", which is a submodule`},
		{"file for a submodule", archiveBytes(t, archiveEntry{"export/mod", "x\n", tar.TypeReg, 0o664}, archivedModA, archivedModB, archivedVendor, archivedVendorLib, archivedReadme), honest, `content at "mod", which is a submodule`},
		{"changed blob", archiveBytes(t, archivedMod, archiveEntry{"export/mod-a", "A\n", tar.TypeReg, 0o664}, archivedModB, archivedVendor, archivedVendorLib, archivedReadme), honest, `"mod-a" differs from blob 78981922613b2afb6025042ff6bd878ac1994e85`},
		{"changed blob below", archiveBytes(t, archivedMod, archivedModA, archivedModB, archivedVendorLib, archiveEntry{"export/vendor/readme", "other\n", tar.TypeReg, 0o664}), honest, `"vendor/readme" differs from blob`},
		{"changed mode", archiveBytes(t, archivedMod, archiveEntry{"export/mod-a", "a\n", tar.TypeReg, 0o775}, archivedModB, archivedVendor, archivedVendorLib, archivedReadme), honest, `"mod-a" has another type or mode`},
		{"symbolic link for a file", archiveBytes(t, archivedMod, archiveEntry{"export/mod-a", "a\n", tar.TypeSymlink, 0o777}, archivedModB, archivedVendor, archivedVendorLib, archivedReadme), honest, `"mod-a" has another type or mode`},
		{"file for a directory", archiveBytes(t, archivedMod, archivedModA, archivedModB, archiveEntry{"export/vendor", "x\n", tar.TypeReg, 0o664}), honest, `"vendor" has another type or mode`},
		{"directory for a file", archiveBytes(t, archivedMod, archiveEntry{"export/mod-a/x", "a\n", tar.TypeReg, 0o664}, archivedModB, archivedVendor, archivedVendorLib, archivedReadme), honest, `"mod-a" has another type or mode`},
	} {
		t.Run(test.name, func(t *testing.T) {
			base, pin := submoduleBase(t)
			var rejections []error
			provider := snapshot.New(base, snapshot.Config{
				Authorize: func(context.Context, string) error { return nil },
				FetchArchive: func(context.Context, string, string) (snapshot.Archive, error) {
					return snapshot.Archive{Body: io.NopCloser(bytes.NewReader(test.data)), TreeID: submoduleTree, StripTopLevel: true, ReadTree: test.readTree}, nil
				},
				Rejected: func(repo, commit string, err error) {
					if repo != "repo" || commit != pin {
						t.Errorf("rejection reported for %s at %s", repo, commit)
					}
					rejections = append(rejections, err)
				},
			})
			if err := provider.(scm.SearchPreparer).PrepareSearch(ctx, "repo", pin); err != nil {
				t.Fatal(err)
			}
			if len(rejections) != 1 || !strings.Contains(rejections[0].Error(), test.reason) {
				t.Fatalf("rejections = %v, want one mentioning %q", rejections, test.reason)
			}
			if data, err := provider.ReadFile(ctx, "repo", pin, "mod-a"); err != nil || string(data) != "a\n" || base.reads != 1 {
				t.Fatalf("fallback = %q, %v, %d reads", data, err, base.reads)
			}
		})
	}
}

// The limits on entries and on tree lookups hold for what the tree adds to
// the archive.
func TestArchiveReconciliationIsBounded(t *testing.T) {
	ctx := context.Background()
	base, pin := submoduleBase(t)
	for _, test := range []struct {
		name   string
		limits snapshot.Config
		reason string
	}{
		// The archive has one entry, and the root tree three more.
		{"entries", snapshot.Config{MaxEntries: 3}, "more than 3 entries"},
		{"cache", snapshot.Config{MaxCacheBytes: 1400}, "exceeds the cache of 1400 bytes"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var rejections []error
			config := test.limits
			config.Authorize = func(context.Context, string) error { return nil }
			config.FetchArchive = func(context.Context, string, string) (snapshot.Archive, error) {
				var lookups []string
				return snapshot.Archive{
					Body: io.NopCloser(bytes.NewReader(archiveBytes(t, archivedModA))), TreeID: submoduleTree, StripTopLevel: true,
					ReadTree: readTrees(submoduleTrees, &lookups),
				}, nil
			}
			config.Rejected = func(_, _ string, err error) { rejections = append(rejections, err) }
			provider := snapshot.New(base, config)
			if err := provider.(scm.SearchPreparer).PrepareSearch(ctx, "repo", pin); err != nil {
				t.Fatal(err)
			}
			if len(rejections) != 1 || !strings.Contains(rejections[0].Error(), test.reason) {
				t.Fatalf("rejections = %v, want one mentioning %q", rejections, test.reason)
			}
		})
	}
}

// A host learns why an archive was not used, and nothing when the search
// was cancelled or the archive was accepted.
func TestRejectedArchivesAreReported(t *testing.T) {
	memory := scm.NewMemory()
	pin, err := memory.Seed("repo", "main", map[string][]byte{"only": []byte("base\n")})
	if err != nil {
		t.Fatal(err)
	}
	good := archiveBytes(t, archiveEntry{"only", "base\n", tar.TypeReg, 0o644})
	const tree = "06e3c751e1a1d9851c902885cdfb95d921a784a7"
	unavailable := errors.New("archive server unavailable")
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, test := range []struct {
		name    string
		ctx     context.Context
		archive func() (snapshot.Archive, error)
		limits  snapshot.Config
		reason  string // empty when nothing is reported
	}{
		{"accepted", context.Background(), func() (snapshot.Archive, error) {
			return snapshot.Archive{Body: io.NopCloser(bytes.NewReader(good)), TreeID: tree}, nil
		}, snapshot.Config{}, ""},
		{"download failed", context.Background(), func() (snapshot.Archive, error) { return snapshot.Archive{}, unavailable }, snapshot.Config{}, "archive server unavailable"},
		{"no body", context.Background(), func() (snapshot.Archive, error) { return snapshot.Archive{TreeID: tree}, nil }, snapshot.Config{}, "no archive"},
		{"tree mismatch", context.Background(), func() (snapshot.Archive, error) {
			return snapshot.Archive{Body: io.NopCloser(bytes.NewReader(archiveBytes(t, archiveEntry{"only", "other\n", tar.TypeReg, 0o644}))), TreeID: tree}, nil
		}, snapshot.Config{}, "does not match the commit's tree " + tree + ";"},
		{"entry limit", context.Background(), func() (snapshot.Archive, error) {
			return snapshot.Archive{Body: io.NopCloser(bytes.NewReader(archiveBytes(t, archiveEntry{"only", "base\n", tar.TypeReg, 0o644}, archiveEntry{"dir/", "", tar.TypeDir, 0o755}))), TreeID: tree}, nil
		}, snapshot.Config{MaxEntries: 1}, "more than 1 entries"},
		{"size limit", context.Background(), func() (snapshot.Archive, error) {
			return snapshot.Archive{Body: io.NopCloser(bytes.NewReader(good)), TreeID: tree}, nil
		}, snapshot.Config{MaxEntryBytes: 4}, "4 bytes"},
		{"cancelled", cancelled, func() (snapshot.Archive, error) {
			return snapshot.Archive{Body: io.NopCloser(bytes.NewReader(good)), TreeID: tree}, nil
		}, snapshot.Config{}, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			var rejections []error
			config := test.limits
			config.Authorize = func(context.Context, string) error { return nil }
			config.FetchArchive = func(context.Context, string, string) (snapshot.Archive, error) { return test.archive() }
			config.Rejected = func(_, _ string, err error) { rejections = append(rejections, err) }
			provider := snapshot.New(memory, config)
			err := provider.(scm.SearchPreparer).PrepareSearch(test.ctx, "repo", pin)
			if (err != nil) != (test.ctx.Err() != nil) {
				t.Fatalf("PrepareSearch error = %v", err)
			}
			if test.reason == "" {
				if len(rejections) != 0 {
					t.Fatalf("unexpected rejections %v", rejections)
				}
				return
			}
			if len(rejections) != 1 || !strings.Contains(rejections[0].Error(), test.reason) {
				t.Fatalf("rejections = %v, want one mentioning %q", rejections, test.reason)
			}
		})
	}
}
