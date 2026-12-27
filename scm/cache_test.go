package scm

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"testing"
)

type countingSource struct {
	Provider
	files int
	dirs  int
}

func (s *countingSource) ReadFile(_ context.Context, _, commit, name string) ([]byte, error) {
	s.files++
	return []byte(commit + "/" + name), nil
}

func (s *countingSource) ReadDir(context.Context, string, string, string) ([]Entry, error) {
	s.dirs++
	return []Entry{{Name: "file", Mode: 0644}}, nil
}

func TestCacheAuthorizationAndIsolation(t *testing.T) {
	source := new(countingSource)
	allowed, checks := true, 0
	provider := NewCache(source, 4096, func(_ context.Context, repo string) error {
		checks++
		if repo != "repo" || !allowed {
			return fs.ErrPermission
		}
		return nil
	})
	ctx := context.Background()
	for range 3 {
		file, err := provider.ReadFile(ctx, "repo", "sha", "file")
		if err != nil || string(file) != "sha/file" {
			t.Fatalf("read file: %q, %v", file, err)
		}
		file[0] = '!'
		entries, err := provider.ReadDir(ctx, "repo", "sha", "")
		if err != nil || !slices.Equal(entries, []Entry{{Name: "file", Mode: 0644}}) {
			t.Fatalf("read dir: %v, %v", entries, err)
		}
		entries[0].Name = "modified"
	}
	allowed = false
	if _, err := provider.ReadFile(ctx, "repo", "sha", "file"); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("revoked file access: %v", err)
	}
	if _, err := provider.ReadDir(ctx, "repo", "sha", ""); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("revoked directory access: %v", err)
	}
	if source.files != 1 || source.dirs != 1 || checks != 8 {
		t.Fatalf("file reads %d, directory reads %d, access checks %d", source.files, source.dirs, checks)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := provider.ReadFile(canceled, "repo", "sha", "file"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read: %v", err)
	}
}

func TestCacheEvictsAndSeparatesPinnedRevisions(t *testing.T) {
	ctx := context.Background()
	source := new(countingSource)
	// The budget fits two file entries.
	provider := NewCache(source, 700, func(context.Context, string) error { return nil })
	for _, revision := range []string{"a", "b", "a", "c", "a", "b"} {
		file, err := provider.ReadFile(ctx, "repo", revision, "file")
		if err != nil || string(file) != revision+"/file" {
			t.Fatalf("read revision %s: %q, %v", revision, file, err)
		}
	}
	if source.files != 4 {
		t.Fatalf("provider read %d files, want 4", source.files)
	}
}

type treeSource struct {
	Provider
	reads int
}

func (s *treeSource) ListTree(_ context.Context, _, commit, dir string) ([]TreeEntry, error) {
	s.reads++
	return []TreeEntry{
		{Name: "run", Mode: 0o755, OID: commit},
		{Name: "data", Mode: fs.ModeDir | 0o755, OID: dir},
	}, nil
}

func TestCacheSharesTreeAndChildLookups(t *testing.T) {
	ctx := t.Context()
	source := new(treeSource)
	allowed := true
	p := NewCache(source, 4096, func(context.Context, string) error {
		if !allowed {
			return fs.ErrPermission
		}
		return nil
	})
	entries, err := p.ReadDir(ctx, "repo", "tip", "sub")
	if err != nil || len(entries) != 2 {
		t.Fatalf("ReadDir = %v, %v", entries, err)
	}
	entries[0] = Entry{}
	tree, err := ListTree(ctx, p, "repo", "tip", "sub")
	if err != nil || len(tree) != 2 || tree[0].OID != "tip" || tree[1].OID != "sub" {
		t.Fatalf("ListTree = %v, %v", tree, err)
	}
	tree[0] = TreeEntry{}
	run, found, err := LookupEntry(ctx, p, "repo", "tip", "sub", "run")
	if err != nil || !found || run != (Entry{Name: "run", Mode: 0o755}) {
		t.Fatalf("LookupEntry = %v, %v, %v", run, found, err)
	}
	if _, found, err := LookupEntry(ctx, p, "repo", "tip", "sub", "missing"); err != nil || found {
		t.Fatalf("missing child = %v, %v", found, err)
	}
	blob, found, err := LookupTreeEntry(ctx, p, "repo", "tip", "sub", "run")
	if err != nil || !found || blob.Entry() != run || blob.OID != "tip" {
		t.Fatalf("LookupTreeEntry = %v, %v, %v", blob, found, err)
	}
	if source.reads != 1 {
		t.Fatalf("read tree %d times, want 1", source.reads)
	}
	allowed = false
	if _, _, err := LookupEntry(ctx, p, "repo", "tip", "sub", "run"); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("revoked lookup: %v", err)
	}
	if _, _, err := LookupTreeEntry(ctx, p, "repo", "tip", "sub", "run"); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("revoked tree entry lookup: %v", err)
	}
	if _, err := ListTree(ctx, p, "repo", "tip", "sub"); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("revoked listing: %v", err)
	}
}

func TestOversizedTreeLookup(t *testing.T) {
	source := new(treeSource)
	p := NewCache(source, 1024, func(context.Context, string) error { return nil })
	for range 2 {
		entry, found, err := LookupEntry(t.Context(), p, "repo", strings.Repeat("a", 360), "sub", "data")
		if err != nil || !found || !entry.Mode.IsDir() {
			t.Fatalf("uncached child = %v, %v, %v", entry, found, err)
		}
	}
	// The commit ID is charged both as a key and as the first entry's OID.
	if source.reads != 2 {
		t.Fatalf("oversized tree read %d times, want 2", source.reads)
	}
}

type invalidDirectory struct{ Provider }

func (invalidDirectory) ReadDir(context.Context, string, string, string) ([]Entry, error) {
	return []Entry{{Name: "file"}, {Name: "bad/name"}}, nil
}

func TestLookupChecksWholeDirectory(t *testing.T) {
	for _, p := range []Provider{invalidDirectory{}, NewCache(invalidDirectory{}, 4096, func(context.Context, string) error { return nil })} {
		if _, _, err := LookupEntry(t.Context(), p, "repo", "tip", "", "file"); err == nil {
			t.Errorf("%T accepted an invalid sibling", p)
		}
	}
}

type listedTree struct {
	Provider
	entries []TreeEntry
}

func (p listedTree) ListTree(context.Context, string, string, string) ([]TreeEntry, error) {
	return p.entries, nil
}

func TestLookupTreeEntryValidatesSiblingsAndKeepsFirstMatch(t *testing.T) {
	first := TreeEntry{Name: "file", Mode: 0o644, OID: "first"}
	source := listedTree{entries: []TreeEntry{first, {Name: "file", Mode: 0o755, OID: "second"}}}
	allow := func(context.Context, string) error { return nil }
	for _, p := range []Provider{source, NewCache(source, 0, allow), NewCache(source, 4096, allow)} {
		entry, found, err := LookupTreeEntry(t.Context(), p, "repo", "tip", "", "file")
		if err != nil || !found || entry != first {
			t.Errorf("%T: lookup = %v, %v, %v", p, entry, found, err)
		}
		if _, found, err := LookupTreeEntry(t.Context(), p, "repo", "tip", "", "missing"); err != nil || found {
			t.Errorf("%T: missing child = %v, %v", p, found, err)
		}
	}
	source.entries[1].Name = "bad/name"
	for _, p := range []Provider{source, NewCache(source, 4096, allow)} {
		if _, _, err := LookupTreeEntry(t.Context(), p, "repo", "tip", "", "file"); err == nil {
			t.Errorf("%T accepted an invalid sibling", p)
		}
	}
}

type lookupOnly struct{ Provider }

func (lookupOnly) LookupEntry(_ context.Context, _, _, _, name string) (Entry, bool, error) {
	return Entry{Name: name, Mode: 0o755}, true, nil
}

func TestLookupTreeEntryWithoutIDs(t *testing.T) {
	entry, found, err := LookupTreeEntry(t.Context(), lookupOnly{}, "repo", "tip", "", "run")
	if err != nil || !found || entry != (TreeEntry{Name: "run", Mode: 0o755}) {
		t.Fatalf("lookup without IDs = %v, %v, %v", entry, found, err)
	}
}
