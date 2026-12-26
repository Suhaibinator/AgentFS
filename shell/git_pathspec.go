package shell

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"strings"

	"github.com/Suhaibinator/AgentFS/vfs"
	"mvdan.cc/sh/v3/pattern"
)

// An ordinary pathspec selects a literal file or subtree. A nonempty
// scope is the directory where a wildcard can start matching.
type gitPathspec struct {
	argument, literal, scope string
	directoryOnly            bool
	pattern                  *regexp.Regexp
}

func (r gitRepo) pathspec(arg string) (gitPathspec, error) {
	spec := gitPathspec{
		argument: arg, literal: r.call.FS.Abs(arg),
		directoryOnly: strings.HasSuffix(arg, "/") || strings.HasSuffix(arg, "/."),
	}
	if !r.owns(spec.literal) {
		return spec, fmt.Errorf("path outside Git mount: %s", arg)
	}
	clean := path.Clean(arg)
	scope := r.call.FS.State.Cwd
	if path.IsAbs(clean) {
		scope, clean = r.root, r.relative(spec.literal)
	}
	meta := strings.IndexAny(clean, `\*?[`)
	if meta < 0 {
		return spec, nil
	}
	if slash := strings.LastIndexByte(clean[:meta], '/'); slash >= 0 {
		scope, clean = path.Join(scope, clean[:slash]), clean[slash+1:]
	}
	if !r.owns(scope) {
		return spec, fmt.Errorf("path outside Git mount: %s", arg)
	}
	spec.scope = scope
	// Wildcards in ordinary Git pathspecs span separators. A pathspec ending
	// in a slash can only match an actual directory of that literal spelling.
	if !spec.directoryOnly {
		expr, err := pattern.Regexp(patternBytes(clean), pattern.EntireString|pattern.NoGlobStar)
		if err == nil {
			spec.pattern, err = regexp.Compile(expr)
			if err != nil {
				return spec, fmt.Errorf("invalid Git pathspec %q: %w", arg, err)
			}
		}
		// Even a malformed wildcard can match its exact literal spelling.
	}
	return spec, nil
}

func (g gitPathspec) matches(p string) bool {
	if gitWithin(p, g.literal) {
		return p != g.literal || !g.directoryOnly
	}
	if g.pattern == nil || p == g.scope || !gitWithin(p, g.scope) {
		return false
	}
	suffix := strings.TrimPrefix(strings.TrimPrefix(p, g.scope), "/")
	return g.pattern.MatchString(patternBytes(suffix))
}

func (r gitRepo) addAncestors(paths map[string]vfs.Node, p string) {
	state := r.call.FS.State
	for p := path.Dir(p); p != r.root && r.owns(p); p = path.Dir(p) {
		if _, changed := state.Overlay[p]; changed || state.Index[p].Kind == vfs.File {
			paths[p] = vfs.Node{}
		}
	}
}

func (r gitRepo) addGlobPaths(ctx context.Context, glob gitPathspec, paths map[string]vfs.Node, ignores *gitIgnores) error {
	entry, err := r.call.FS.Stat(ctx, glob.literal)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	matched := err == nil && (!glob.directoryOnly || entry.Mode.IsDir())
	if matched {
		r.addAncestors(paths, glob.literal)
	}
	candidates := r.candidates(glob.scope)
	for _, p := range gitPaths(candidates) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !glob.matches(p) {
			continue
		}
		working, tracked, err := r.addGlobFile(ctx, p)
		if err != nil {
			return err
		}
		if !tracked {
			if !working {
				continue
			}
			ignored, err := ignores.ignored(ctx, p)
			if err != nil {
				return err
			}
			if ignored {
				continue
			}
		}
		matched = true
		paths[p] = vfs.Node{}
		if working {
			r.addAncestors(paths, p)
		}
	}
	// The staging map only needs changed paths. A glob that also matches
	// an unmodified tracked file succeeds even when it stages nothing.
	if !matched && glob.pattern != nil {
		matched, err = r.hasUnchangedGlobMatch(ctx, glob, candidates)
		if err != nil {
			return err
		}
	}
	if !matched {
		return fmt.Errorf("pathspec did not match: %s", glob.argument)
	}
	return nil
}

func (r gitRepo) addGlobFile(ctx context.Context, p string) (working, tracked bool, err error) {
	fsys := r.call.FS
	entry, err := fsys.Stat(ctx, p)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, false, err
	}
	working = err == nil && !entry.Mode.IsDir()
	if node, ok := fsys.State.Index[p]; ok {
		return working, node.Kind == vfs.File, nil
	}
	entry, err = fsys.BaseStat(ctx, p)
	if errors.Is(err, fs.ErrNotExist) {
		return working, false, nil
	}
	return working, err == nil && !entry.Mode.IsDir(), err
}

func (r gitRepo) hasUnchangedGlobMatch(ctx context.Context, glob gitPathspec, checked map[string]vfs.Node) (bool, error) {
	entry, err := r.call.FS.Stat(ctx, glob.scope)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && !entry.Mode.IsDir()) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	dirs := []string{glob.scope}
	for len(dirs) > 0 {
		dir := dirs[len(dirs)-1]
		dirs = dirs[:len(dirs)-1]
		entries, err := r.call.FS.ReadDir(ctx, dir)
		if err != nil {
			return false, err
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			p := path.Join(dir, entry.Name)
			if !r.owns(p) {
				continue
			}
			if entry.Mode.IsDir() {
				dirs = append(dirs, p)
				continue
			}
			if _, seen := checked[p]; !seen && glob.matches(p) {
				return true, nil
			}
		}
	}
	return false, nil
}
