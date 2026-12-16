package scm

import (
	"context"
	"fmt"
	"io/fs"
	"strings"
)

// TreeEntry describes an immediate child of an immutable Git tree. OID is
// the ID of the blob, tree or gitlink commit, or empty when unknown.
type TreeEntry struct {
	Name string
	Mode fs.FileMode
	OID  string
}

// Entry returns the name and mode used by ReadDir.
func (e TreeEntry) Entry() Entry {
	return Entry{Name: e.Name, Mode: e.Mode}
}

// TreeLister optionally supplies ReadDir's entries with Git object IDs.
// Implementations must enforce the same access and filtering as ReadDir.
// Within one repository, equal nonempty IDs and modes must identify
// identical contents, including all descendants of a directory.
type TreeLister interface {
	ListTree(ctx context.Context, repo, commit, dir string) ([]TreeEntry, error)
}

// ListTree uses the provider's tree metadata when available, otherwise it
// returns the ordinary directory listing with unknown object IDs.
func ListTree(ctx context.Context, p Provider, repo, commit, dir string) ([]TreeEntry, error) {
	if lister, ok := p.(TreeLister); ok {
		return lister.ListTree(ctx, repo, commit, dir)
	}
	entries, err := p.ReadDir(ctx, repo, commit, dir)
	if err != nil || entries == nil {
		return nil, err
	}
	tree := make([]TreeEntry, len(entries))
	for i, e := range entries {
		tree[i] = TreeEntry{Name: e.Name, Mode: e.Mode}
	}
	return tree, nil
}

// DirEntries returns a caller-owned directory listing without object IDs.
func DirEntries(tree []TreeEntry) []Entry {
	if tree == nil {
		return nil
	}
	entries := make([]Entry, len(tree))
	for i, e := range tree {
		entries[i] = e.Entry()
	}
	return entries
}

// EntryLookup optionally looks up a single immediate child without copying
// the directory. Implementations must check access as for ReadDir and use
// only validated listings. A missing child returns false and no error.
type EntryLookup interface {
	LookupEntry(ctx context.Context, repo, commit, dir, name string) (Entry, bool, error)
}

// LookupEntry finds one child of dir without resolving links.
func LookupEntry(ctx context.Context, p Provider, repo, commit, dir, name string) (Entry, bool, error) {
	if lookup, ok := p.(EntryLookup); ok {
		return lookup.LookupEntry(ctx, repo, commit, dir, name)
	}
	entries, err := p.ReadDir(ctx, repo, commit, dir)
	if err != nil {
		return Entry{}, false, err
	}
	var found Entry
	for _, e := range entries {
		if err := ValidateEntryName(e.Name); err != nil {
			return Entry{}, false, err
		}
		if found.Name == "" && e.Name == name {
			found = e
		}
	}
	return found, found.Name != "", nil
}

// ValidateEntryName checks that a repository entry is one path component.
func ValidateEntryName(name string) error {
	if !fs.ValidPath(name) || strings.ContainsAny(name, "/\x00") || name == "." {
		return fmt.Errorf("invalid repository entry %q", name)
	}
	return nil
}
