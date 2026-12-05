package shell

import (
	"context"
	"fmt"
	"io/fs"
	"path"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

type ripgrepIgnoreError struct {
	err error
}

func (e *ripgrepIgnoreError) Error() string { return e.err.Error() }
func (e *ripgrepIgnoreError) Unwrap() error { return e.err }

// ripgrepIgnoreReadDir inspects ignore files using the same directory entries
// the traversal consumes. An explicit file argument never calls this reader.
func ripgrepIgnoreReadDir(filesystem *vfs.FS, target string) func(context.Context, string) ([]scm.Entry, error) {
	root := filesystem.Abs(target)
	gitDirs := make(map[string]bool)
	check := func(ctx context.Context, dir string, entries []scm.Entry) error {
		_, _, mounted := filesystem.MountFor(dir)
		for _, entry := range entries {
			if entry.Name == ".git" && (entry.Mode.IsDir() || entry.Mode.IsRegular()) {
				gitDirs[dir] = true
				break
			}
		}
		for _, entry := range entries {
			isLink := entry.Mode.Type() == fs.ModeSymlink
			if !entry.Mode.IsRegular() && !isLink {
				continue
			}
			switch entry.Name {
			case ".ignore", ".rgignore":
			case ".gitignore":
				isRepo := mounted
				for parent := dir; !isRepo; parent = path.Dir(parent) {
					isRepo = gitDirs[parent]
					if parent == "/" {
						break
					}
				}
				if !isRepo {
					continue
				}
			default:
				continue
			}
			filename := path.Join(dir, entry.Name)
			if isLink {
				return &ripgrepIgnoreError{fmt.Errorf("symlinked ignore file %q is unsupported. Use rg --no-ignore to search without ignore rules", filename)}
			}
			data, err := filesystem.ReadFile(ctx, filename)
			if err != nil {
				return &ripgrepIgnoreError{fmt.Errorf("cannot check ignore file %q: %w. Use rg --no-ignore to search without ignore rules", filename, err)}
			}
			if len(data) > 0 {
				return &ripgrepIgnoreError{fmt.Errorf("ignore rules in %q are unsupported. Use rg --no-ignore to search without ignore rules", filename)}
			}
		}
		return nil
	}
	return func(ctx context.Context, dir string) ([]scm.Entry, error) {
		entries, err := filesystem.ReadDir(ctx, dir)
		if err != nil {
			return nil, err
		}
		abs := filesystem.Abs(dir)
		if abs == root {
			var ancestors []string
			for parent := abs; parent != "/"; {
				parent = path.Dir(parent)
				ancestors = append(ancestors, parent)
			}
			for i := len(ancestors) - 1; i >= 0; i-- {
				parent := ancestors[i]
				parentEntries, err := filesystem.ReadDir(ctx, parent)
				if err != nil {
					return nil, &ripgrepIgnoreError{fmt.Errorf("cannot check ignore files in %q: %w. Use rg --no-ignore to search without ignore rules", parent, err)}
				}
				if err := check(ctx, parent, parentEntries); err != nil {
					return nil, err
				}
			}
		}
		return entries, check(ctx, abs, entries)
	}
}
