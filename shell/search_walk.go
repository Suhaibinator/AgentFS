package shell

import (
	"cmp"
	"context"
	"io/fs"
	"math"
	"slices"
	"strings"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

// Search keeps the logical spelling for output and command-line patterns.
// Only the resolved virtual path is used to access a mount.
type searchWalker struct {
	filesystem *vfs.FS
	options    *textSearch
	ripgrep    bool
	prepare    func(string) error
	file       func(resolved, display string, depth int) error
	unreadable func(string, bool, error) error
	loop       func(display, ancestor string) error
}

// A normal search streams files in the VFS's per-directory path order.
// Reverse path order and modification time require comparing candidates
// across all operands. Keep names only, and read each file at dispatch.
func (w searchWalker) walkAll(ctx context.Context, paths []string) error {
	type candidate struct {
		name, display, key string
		stamp              int64
		depth              int
	}
	var pending []candidate
	dispatch := w.file
	o := w.options
	if o.modified || o.reverse {
		w.file = func(name, display string, depth int) error {
			c := candidate{name: name, display: display, depth: depth}
			if o.modified {
				// The VFS uses a common baseline for immutable Git entries.
				// A live pipe is newer than the existing files.
				if name == "" {
					c.stamp = math.MaxInt64
				} else {
					c.stamp = w.filesystem.State.Modified[w.filesystem.Abs(name)]
				}
			} else {
				// Compare path components, so dir/file sorts before dir.txt.
				c.key = strings.ReplaceAll(display, "/", "\x00")
			}
			pending = append(pending, c)
			return nil
		}
	}
	for _, target := range paths {
		if target == "-" {
			if err := w.file("", "<stdin>", 0); err != nil {
				return err
			}
			continue
		}
		if err := w.walk(ctx, target); err != nil {
			if err == stopTextSearch {
				return err
			}
			if err := w.unreadable(target, len(paths) == 1 || o.singleThread, err); err != nil {
				return err
			}
		}
	}
	slices.SortStableFunc(pending, func(a, b candidate) int {
		if o.reverse {
			a, b = b, a
		}
		if o.modified {
			return cmp.Compare(a.stamp, b.stamp)
		}
		return strings.Compare(a.key, b.key)
	})
	for _, c := range pending {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := dispatch(c.name, c.display, c.depth); err != nil {
			return err
		}
	}
	return nil
}

func (w searchWalker) walk(ctx context.Context, root string) error {
	actual, entry, err := resolveTextPath(ctx, w.filesystem, root)
	// A file or missing operand breaks the chain of shared parent
	// diagnostics. Standard input bypasses walk and leaves it intact.
	if w.ripgrep && (err != nil || !entry.Mode.IsDir()) {
		w.options.previousDir = ""
	}
	if err != nil {
		return err
	}
	o := w.options
	if !w.ripgrep && !o.flags['r'] {
		if o.grepFilters.visible(root, entry.Mode.IsDir(), true) {
			return w.file(actual, root, 0)
		}
		return nil
	}
	readDir := func(ctx context.Context, _, resolved string) ([]scm.Entry, error) {
		return w.filesystem.ReadDir(ctx, resolved)
	}
	if w.ripgrep {
		readDir = ripgrepIgnoreReadDir(w.filesystem, root, actual, o)
	} else if trimmed := strings.TrimRight(root, "/"); trimmed != "" {
		// GNU grep walks with fts, which drops trailing slashes.
		root = trimmed
	}
	ancestors := make(map[string]string)
	var visit func(display, resolved string, entry scm.Entry, depth int) error
	visit = func(display, resolved string, entry scm.Entry, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.Mode.Type() == fs.ModeSymlink {
			if !o.follow {
				return nil
			}
			var err error
			resolved, entry, err = resolveTextPath(ctx, w.filesystem, resolved)
			if err != nil {
				return w.unreadable(display, o.singleThread, err)
			}
		}
		if !w.ripgrep && !o.grepFilters.visible(display, entry.Mode.IsDir(), depth == 0) {
			return nil
		}
		if !entry.Mode.IsDir() {
			if depth > 0 && !entry.Mode.IsRegular() {
				return nil
			}
			return w.file(resolved, display, depth)
		}
		if depth == o.maxDepth {
			return nil
		}
		if o.follow {
			key := w.filesystem.Abs(resolved)
			if ancestor, found := ancestors[key]; found {
				return w.loop(display, ancestor)
			}
			ancestors[key] = display
			defer delete(ancestors, key)
		}
		if err := w.prepare(resolved); err != nil {
			return w.unreadable(display, false, err)
		}
		children, err := readDir(ctx, display, resolved)
		if err != nil {
			return w.unreadable(display, o.singleThread, err)
		}
		for _, child := range children {
			shown := strings.TrimSuffix(display, "/") + "/" + child.Name
			next := shown
			if display != resolved {
				next = strings.TrimSuffix(resolved, "/") + "/" + child.Name
			}
			if err := visit(shown, next, child, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	return visit(root, actual, entry, 0)
}
