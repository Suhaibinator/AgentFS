package shell

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/Suhaibinator/AgentFS/vfs"
)

// gitIgnores decides which untracked working-tree paths a repository's
// .gitignore files exclude. Git reads a .gitignore file in the repository
// root and in each directory below it; rules in a deeper file take
// precedence, and everything inside an excluded directory is excluded.
// Tracked paths are never ignored, so callers ask only about untracked ones.
type gitIgnores struct {
	r        gitRepo
	rules    ignoreRules
	loaded   map[string]bool
	excluded map[string]bool // directories already checked
}

func (r gitRepo) ignores() *gitIgnores {
	return &gitIgnores{r: r, rules: make(ignoreRules), loaded: make(map[string]bool), excluded: make(map[string]bool)}
}

// load records the rules in effect within dir, a directory of the working
// tree at or below the repository root.
func (g *gitIgnores) load(ctx context.Context, dir string) error {
	if g.loaded[dir] {
		return nil
	}
	if dir != g.r.root {
		if err := g.load(ctx, path.Dir(dir)); err != nil {
			return err
		}
	}
	var own []ignoreRule
	name := path.Join(dir, ".gitignore")
	entry, err := g.r.call.FS.Stat(ctx, name)
	switch {
	case err == nil && isIgnoreFile(entry):
		if entry.Mode.Type() == fs.ModeSymlink {
			return fmt.Errorf("symlinked ignore file %q is unsupported. Make it a readable regular file so git can tell which paths are ignored", name)
		}
		data, err := g.r.call.FS.ReadFile(ctx, name)
		if err != nil {
			return fmt.Errorf("cannot check ignore file %q: %w. Make it a readable regular file so git can tell which paths are ignored", name, err)
		}
		own = parseIgnoreFile(dir, strings.TrimPrefix(string(data), utf8BOM), false, nil)
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return err
	}
	g.rules.extend(dir, own)
	g.loaded[dir] = true
	return nil
}

// excludedAt returns the shallowest path that the rules exclude among the
// directories between the repository root and p, and p itself, or "" when
// p is not ignored. isDir tells whether p is a directory.
func (g *gitIgnores) excludedAt(ctx context.Context, p string, isDir bool) (string, error) {
	if p == g.r.root {
		return "", nil
	}
	current := g.r.root
	parts := strings.Split(g.r.relative(p), "/")
	for i, part := range parts {
		current = path.Join(current, part)
		last := i == len(parts)-1
		if !last {
			excluded, ok := g.excluded[current]
			if !ok {
				if err := g.load(ctx, path.Dir(current)); err != nil {
					return "", err
				}
				excluded = g.rules.excludes(current, true)
				g.excluded[current] = excluded
			}
			if excluded {
				return current, nil
			}
			continue
		}
		if err := g.load(ctx, path.Dir(current)); err != nil {
			return "", err
		}
		if g.rules.excludes(current, isDir) {
			return current, nil
		}
	}
	return "", nil
}

// ignored reports whether the untracked file p is ignored.
func (g *gitIgnores) ignored(ctx context.Context, p string) (bool, error) {
	excluded, err := g.excludedAt(ctx, p, false)
	return excluded != "", err
}

// gitTracked answers whether the index has files beneath a directory, which
// decides whether git status shows an untracked directory as a whole.
type gitTracked struct {
	r     gitRepo
	cache map[string]bool
}

// under reports whether the index holds a file inside dir: a staged file, or
// a file of HEAD that is not staged for deletion.
func (t *gitTracked) under(ctx context.Context, dir string) (bool, error) {
	if tracked, ok := t.cache[dir]; ok {
		return tracked, nil
	}
	state := t.r.call.FS.State
	tracked := false
	for p, node := range state.Index {
		if node.Kind == vfs.File && p != dir && gitWithin(p, dir) {
			tracked = true
			break
		}
	}
	if !tracked {
		var err error
		if tracked, err = t.baseUnder(ctx, dir); err != nil {
			return false, err
		}
	}
	t.cache[dir] = tracked
	return tracked, nil
}

func (t *gitTracked) baseUnder(ctx context.Context, dir string) (bool, error) {
	entries, err := t.r.call.FS.BaseDir(ctx, dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || isNotDirectory(ctx, t.r, dir) {
			return false, nil
		}
		return false, err
	}
	for _, entry := range entries {
		child := path.Join(dir, entry.Name)
		if entry.Mode.IsDir() {
			tracked, err := t.baseUnder(ctx, child)
			if tracked || err != nil {
				return tracked, err
			}
			continue
		}
		if t.r.call.FS.State.Index[child].Kind != vfs.Delete {
			return true, nil
		}
	}
	return false, nil
}

// isNotDirectory reports whether HEAD has a non-directory at p.
func isNotDirectory(ctx context.Context, r gitRepo, p string) bool {
	entry, err := r.call.FS.BaseStat(ctx, p)
	return err == nil && !entry.Mode.IsDir()
}
