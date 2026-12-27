package vfs

import (
	"context"
	"slices"
	"sort"
	"strings"

	"github.com/Suhaibinator/AgentFS/scm"
)

// directoryLayers reports which overlay layers can contribute children and
// whether the pinned repository tree remains visible. A file or tombstone
// hides older children even if a later change recreates the directory.
func (v view) directoryLayers(dir string) (start int, useRemote bool) {
	for i, l := range slices.Backward(v.layers) {
		nodes := l.nodes
		if n := nodes[dir]; n.Kind == Delete || n.Kind == File || ancestorKind(nodes, dir, Delete) || ancestorKind(nodes, dir, File) {
			return i, false
		}
	}
	return 0, v.root != ""
}

// SearchPreparation returns a callback for directories reached by one search.
// It warms each visited repository commit at most once. Search still reads
// the same layered workspace through Stat, ReadDir and ReadFile.
func (f *FS) SearchPreparation() func(context.Context, string) error {
	type key struct{ provider, repo, commit string }
	prepared := make(map[key]bool)
	return func(ctx context.Context, dir string) error {
		abs, err := f.checkedPath(ctx, dir, true)
		if err != nil {
			return err
		}
		v := f.view(abs, true)
		preparer, ok := v.provider().(scm.SearchPreparer)
		if !ok {
			return nil
		}
		mount := key{v.mount.Provider, v.mount.Repository, v.mount.Commit}
		if prepared[mount] {
			return nil
		}
		if _, useRemote := v.directoryLayers(abs); !useRemote {
			return nil
		}
		prepared[mount] = true
		return readFailure(ctx, preparer.PrepareSearch(ctx, mount.repo, mount.commit))
	}
}

type searchIndex struct {
	version *directoryVersion
	overlay []layer
	byRoot  map[string][]layer
}

// WithSearchIndex returns a read-only view for one recursive search. It
// shares live buffers and State with f. Use it on one goroutine. Edits
// through the FS during a host callback invalidate the index automatically.
// For direct map edits during the search, call State.InvalidateSearchIndexes.
func (f *FS) WithSearchIndex() *FS {
	if len(f.State.Overlay) == 0 && len(f.State.Pending) == 0 {
		return f
	}
	indexed := *f
	indexed.search = newSearchIndex(f.State)
	return &indexed
}

func newSearchIndex(s *State) *searchIndex {
	idx := &searchIndex{version: s.directoryVersion}
	if len(s.Overlay) != 0 {
		idx.overlay = []layer{{nodes: s.Overlay, index: new(layerIndex)}}
	}
	if len(s.Pending) != 0 {
		idx.byRoot = make(map[string][]layer, len(s.Pending))
	}
	for root, commits := range s.Pending {
		layers := make([]layer, 0, len(commits)+1)
		for _, commit := range commits {
			layers = append(layers, layer{nodes: commit.Changes, index: new(layerIndex)})
		}
		idx.byRoot[root] = append(layers, idx.overlay...)
	}
	return idx
}

// Keep just one path per edit, even when a path implies many directories.
// A deletion removes a direct child but cannot imply any parent directories.
type layerIndex struct {
	live    []string
	deleted map[string][]string
}

// descendants returns the suffix starting at the first possible descendant.
// All matches are contiguous because prefix includes the trailing slash.
func (idx *layerIndex) descendants(prefix string) []string {
	i, _ := slices.BinarySearch(idx.live, prefix)
	return idx.live[i:]
}

func (idx *layerIndex) build(nodes map[string]Node) {
	idx.live = make([]string, 0, len(nodes))
	for key, n := range nodes {
		if n.Kind != Delete {
			idx.live = append(idx.live, key)
			continue
		}
		if idx.deleted == nil {
			idx.deleted = make(map[string][]string)
		}
		slash := strings.LastIndexByte(key, '/') + 1
		parent, name := key[:slash], key[slash:]
		idx.deleted[parent] = append(idx.deleted[parent], name)
	}
	slices.Sort(idx.live)
}

func (idx *layerIndex) applyChildren(out map[string]scm.Entry, nodes map[string]Node, prefix string) {
	// Build on the first listing. Explicit file operands and unvisited
	// mounts need no sorting.
	if idx.live == nil {
		idx.build(nodes)
	}
	for _, name := range idx.deleted[prefix] {
		delete(out, name)
	}
	paths := idx.descendants(prefix)
	for len(paths) > 0 && strings.HasPrefix(paths[0], prefix) {
		key := paths[0]
		first, _, nested := strings.Cut(key[len(prefix):], "/")
		if !nested {
			out[first] = nodeEntry(first, nodes[key])
			paths = paths[1:]
			continue
		}
		// Emit an implied directory once, unless a direct file hides it.
		child := key[:len(prefix)+len(first)]
		if nodes[child].Kind != File {
			out[first] = directory(first)
		}
		subtree := key[:len(child)+1]
		next := sort.Search(len(paths), func(i int) bool { return !strings.HasPrefix(paths[i], subtree) })
		paths = paths[next:]
	}
}
