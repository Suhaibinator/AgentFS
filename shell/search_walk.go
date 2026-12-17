package shell

import (
	"context"
	"io/fs"
	"strings"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

// Search needs both names. The logical spelling controls output and ignore
// precedence. Only the resolved virtual path is used to access a mount.
type searchWalker struct {
	filesystem *vfs.FS
	options    *textSearch
	ripgrep    bool
	prepare    func(string) error
	file       func(resolved, display string, depth int) error
	unreadable func(string, bool, error) error
	loop       func(display, ancestor string) error
}

func (w searchWalker) walk(ctx context.Context, root string) error {
	actual, entry, err := resolveTextPath(ctx, w.filesystem, root)
	if err != nil {
		return err
	}
	o := w.options
	readDir := func(ctx context.Context, _, resolved string) ([]scm.Entry, error) {
		return w.filesystem.ReadDir(ctx, resolved)
	}
	if w.ripgrep {
		readDir = ripgrepIgnoreReadDir(w.filesystem, root, o)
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
