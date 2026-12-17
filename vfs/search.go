package vfs

import (
	"context"
	"slices"

	"github.com/Suhaibinator/AgentFS/scm"
)

// directoryLayers reports which overlay layers can contribute children and
// whether the pinned repository tree remains visible. A file or tombstone
// hides older children even if a later change recreates the directory.
func (v view) directoryLayers(dir string) (start int, useRemote bool) {
	for i, nodes := range slices.Backward(v.layers) {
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
