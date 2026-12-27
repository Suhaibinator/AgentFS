package snapshot_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"testing"

	"github.com/Suhaibinator/AgentFS/internal/searchscope"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/snapshot"
	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/vfs"
)

type archiveEntry struct {
	name, data string
	kind       byte
	mode       int64
}

func archiveBytes(t *testing.T, entries ...archiveEntry) []byte {
	t.Helper()
	var output bytes.Buffer
	gz := gzip.NewWriter(&output)
	tw := tar.NewWriter(gz)
	for _, entry := range entries {
		header := &tar.Header{Name: entry.name, Mode: entry.mode, Typeflag: entry.kind}
		switch entry.kind {
		case tar.TypeReg:
			header.Size = int64(len(entry.data))
		case tar.TypeSymlink, tar.TypeLink:
			header.Linkname = entry.data
		}
		if err := tw.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if entry.kind == tar.TypeReg {
			if _, err := io.WriteString(tw, entry.data); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

type countedProvider struct {
	scm.Provider
	reads int
}

func (p *countedProvider) ReadDir(ctx context.Context, repo, commit, dir string) ([]scm.Entry, error) {
	p.reads++
	return p.Provider.ReadDir(ctx, repo, commit, dir)
}

func (p *countedProvider) ReadFile(ctx context.Context, repo, commit, name string) ([]byte, error) {
	p.reads++
	return p.Provider.ReadFile(ctx, repo, commit, name)
}

func TestRecursiveSearchUsesVerifiedArchiveAndRespectsOverlay(t *testing.T) {
	ctx := context.Background()
	archive := archiveBytes(t,
		archiveEntry{"export/", "", tar.TypeDir, 0o775},
		archiveEntry{"export/link", "/outside", tar.TypeSymlink, 0o777},
		archiveEntry{"export/nest/script #.sh", "match pinned\n", tar.TypeReg, 0o775},
		archiveEntry{"export/nest/", "", tar.TypeDir, 0o775},
		archiveEntry{"export/nest.ext", "match old\n", tar.TypeReg, 0o664},
	)
	const repo = "project"
	memory := scm.NewMemory()
	initial, err := memory.Seed(repo, "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := memory.Publish(ctx, repo, "main", initial, []scm.Change{
		{Path: "link", Data: []byte("/outside"), Mode: fs.ModeSymlink | 0o777},
		{Path: "nest/script #.sh", Data: []byte("match pinned\n"), Mode: 0o755},
		{Path: "nest.ext", Data: []byte("match old\n"), Mode: 0o644},
	}, "test repository")
	if err != nil {
		t.Fatal(err)
	}
	base := &countedProvider{Provider: memory}
	fetches, denied := 0, false
	provider := snapshot.New(base, snapshot.Config{
		FetchArchive: func(_ context.Context, gotRepo, gotPin string) (snapshot.Archive, error) {
			fetches++
			if gotRepo != repo || gotPin != pin {
				t.Fatalf("archive requested for %s at %s", gotRepo, gotPin)
			}
			return snapshot.Archive{
				Body: io.NopCloser(bytes.NewReader(archive)), TreeID: "b38ec00e4d91b903fb530f5f90feffe33177b328", StripTopLevel: true,
			}, nil
		},
		Authorize: func(context.Context, string) error {
			if denied {
				return fs.ErrPermission
			}
			return nil
		},
	})
	state := vfs.NewState()
	state.Mounts["/repo"] = vfs.Mount{Provider: "test", Repository: repo, Commit: pin}
	workspace, err := vfs.Open(state, map[string]scm.Provider{"test": provider})
	if err != nil {
		t.Fatal(err)
	}
	engine := shell.New()
	run := func(command, expected string) {
		t.Helper()
		var out, stderr bytes.Buffer
		code, err := engine.Run(ctx, workspace, command, &out, &stderr)
		if err != nil || code != 0 || out.String() != expected || stderr.Len() != 0 {
			t.Fatalf("Run(%q) = %d, %v, %q, stderr %q; want %q", command, code, err, out.String(), stderr.String(), expected)
		}
	}
	run("cat /repo/nest.ext; rm /repo/nest.ext; echo 'match overlay' > /repo/nest/overlay", "match old\n")
	if fetches != 0 || base.reads == 0 {
		t.Fatalf("point reads fetched %d archives and used %d pinned reads", fetches, base.reads)
	}
	base.reads = 0
	want := "/repo/nest/overlay:match overlay\n/repo/nest/script #.sh:match pinned\n"
	run("rg match /repo", want)
	run("grep -r match /repo", want)
	if fetches != 1 || base.reads != 0 {
		t.Fatalf("recursive searches fetched %d archives and used %d pinned reads", fetches, base.reads)
	}
	if entry, err := workspace.Stat(ctx, "/repo/nest/script #.sh"); err != nil || entry.Mode != 0o755 {
		t.Fatalf("cached executable mode = %v, %v", entry.Mode, err)
	}
	if _, err := provider.ReadFile(ctx, repo, pin, "link/child"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("symlink descendant error = %v", err)
	}
	if data, err := workspace.ReadBlob(ctx, "/repo/link"); err != nil || string(data) != "/outside" {
		t.Fatalf("cached symlink blob = %q, %v", data, err)
	}
	denied = true
	if _, err := provider.ReadDir(ctx, repo, pin, ""); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("cached directory after grant revocation: %v", err)
	}
	if _, _, err := scm.LookupEntry(ctx, provider, repo, pin, "", "nest"); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("cached entry after grant revocation: %v", err)
	}
	if _, err := scm.ListTree(ctx, provider, repo, pin, ""); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("cached tree after grant revocation: %v", err)
	}
	if _, err := provider.ReadFile(ctx, repo, pin, "nest.ext"); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("cached file after grant revocation: %v", err)
	}
	if _, err := provider.(searchscope.FileReader).ReadFileForSearch(ctx, repo, pin, "nest.ext", []byte("absent")); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("literal miss after grant revocation: %v", err)
	}
}

func TestRejectedArchivesFallBackToPinnedReads(t *testing.T) {
	ctx := context.Background()
	memory := scm.NewMemory()
	pin, err := memory.Seed("repo", "main", map[string][]byte{"only": []byte("base\n")})
	if err != nil {
		t.Fatal(err)
	}
	valid := archiveEntry{"only", "base\n", tar.TypeReg, 0o644}
	good := archiveBytes(t, valid)
	badChecksum := bytes.Clone(good)
	badChecksum[len(badChecksum)-8] ^= 1
	cases := []struct {
		name   string
		data   []byte
		limits snapshot.Config
	}{
		{"malformed", []byte("invalid"), snapshot.Config{}},
		{"truncated gzip", good[:len(good)-5], snapshot.Config{}},
		{"bad gzip checksum", badChecksum, snapshot.Config{}},
		{"archive omission", archiveBytes(t), snapshot.Config{}},
		{"transformed blob", archiveBytes(t, archiveEntry{"only", "substituted\n", tar.TypeReg, 0o644}), snapshot.Config{}},
		{"mode change", archiveBytes(t, archiveEntry{"only", "base\n", tar.TypeReg, 0o755}), snapshot.Config{}},
		{"unsafe path", archiveBytes(t, valid, archiveEntry{"../escape", "data", tar.TypeReg, 0o644}), snapshot.Config{}},
		{"duplicate", archiveBytes(t, valid, valid), snapshot.Config{}},
		{"hard link", archiveBytes(t, valid, archiveEntry{"link", "only", tar.TypeLink, 0o644}), snapshot.Config{}},
		{"symlink ancestor", archiveBytes(t, valid, archiveEntry{"link", "only", tar.TypeSymlink, 0o777}, archiveEntry{"link/child", "data", tar.TypeReg, 0o644}), snapshot.Config{}},
		{"compressed limit", good, snapshot.Config{MaxCompressedBytes: int64(len(good) - 1)}},
		{"uncompressed limit", good, snapshot.Config{MaxUncompressedBytes: 540}},
		{"entry byte limit", good, snapshot.Config{MaxEntryBytes: 4}},
		{"entry count limit", archiveBytes(t, valid, archiveEntry{"dir/", "", tar.TypeDir, 0o755}), snapshot.Config{MaxEntries: 1}},
		{"cache limit", good, snapshot.Config{MaxCacheBytes: 600}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			base := &countedProvider{Provider: memory}
			config := test.limits
			config.Authorize = func(context.Context, string) error { return nil }
			config.FetchArchive = func(context.Context, string, string) (snapshot.Archive, error) {
				return snapshot.Archive{Body: io.NopCloser(bytes.NewReader(test.data)), TreeID: "06e3c751e1a1d9851c902885cdfb95d921a784a7"}, nil
			}
			provider := snapshot.New(base, config)
			if err := provider.(scm.SearchPreparer).PrepareSearch(ctx, "repo", pin); err != nil {
				t.Fatal(err)
			}
			if data, err := provider.ReadFile(ctx, "repo", pin, "only"); err != nil || string(data) != "base\n" || base.reads != 1 {
				t.Fatalf("fallback = %q, %v, %d reads", data, err, base.reads)
			}
		})
	}
}

func TestArchiveCacheEvictsInactiveRepositories(t *testing.T) {
	ctx := context.Background()
	good := archiveBytes(t, archiveEntry{"only", "base\n", tar.TypeReg, 0o644})
	memory := scm.NewMemory()
	var pin string
	for _, repo := range []string{"one", "two"} {
		var err error
		pin, err = memory.Seed(repo, "main", map[string][]byte{"only": []byte("base\n")})
		if err != nil {
			t.Fatal(err)
		}
	}
	base := &countedProvider{Provider: memory}
	provider := snapshot.New(base, snapshot.Config{
		Authorize:     func(context.Context, string) error { return nil },
		MaxCacheBytes: 1200,
		FetchArchive: func(context.Context, string, string) (snapshot.Archive, error) {
			return snapshot.Archive{Body: io.NopCloser(bytes.NewReader(good)), TreeID: "06e3c751e1a1d9851c902885cdfb95d921a784a7"}, nil
		},
	})
	for _, repo := range []string{"one", "two"} {
		if err := provider.(scm.SearchPreparer).PrepareSearch(ctx, repo, pin); err != nil {
			t.Fatal(err)
		}
	}
	for _, repo := range []string{"two", "one"} {
		if _, err := provider.ReadFile(ctx, repo, pin, "only"); err != nil {
			t.Fatal(err)
		}
	}
	if base.reads != 1 {
		t.Fatalf("expected one pinned read for the evicted archive, got %d", base.reads)
	}
}
