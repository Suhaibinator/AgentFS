package shell

import (
	"context"
	"errors"
	"io/fs"
	"path"
	"strings"
	"syscall"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

// resolveTextPath follows links for read-only operands. Resolve every target
// against the effective virtual tree. Never give an SCM adapter an unresolved
// link, hand a path to the OS or follow a link into a different mount.
func resolveTextPath(ctx context.Context, filesystem *vfs.FS, name string) (string, scm.Entry, error) {
	entry, err := filesystem.Stat(ctx, name)
	if err == nil && entry.Mode.Type() != fs.ModeSymlink {
		return name, entry, nil
	}
	// Stat refuses to traverse a link in a parent component.
	if err != nil && (!strings.Contains(name, "/") || !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR)) {
		return "", scm.Entry{}, err
	}
	dir := filesystem.State.Cwd
	if path.IsAbs(name) {
		dir = "/"
	}
	var boundary string
	hops := 0
	for {
		part, rest, more := strings.Cut(name, "/")
		next := path.Join(dir, part)
		root, _, _ := filesystem.MountFor(next)
		if hops > 0 && root != boundary {
			return "", scm.Entry{}, fs.ErrPermission
		}
		entry, err := filesystem.Stat(ctx, next)
		if err != nil {
			return "", scm.Entry{}, err
		}
		if entry.Mode.Type() == fs.ModeSymlink {
			hops++
			if hops > 40 {
				return "", scm.Entry{}, syscall.ELOOP
			}
			boundary = root
			target, err := filesystem.ReadBlob(ctx, next)
			if err != nil {
				return "", scm.Entry{}, err
			}
			if len(target) == 0 {
				return "", scm.Entry{}, fs.ErrNotExist
			}
			if len(target) >= 4096 {
				return "", scm.Entry{}, syscall.ENAMETOOLONG
			}
			name = string(target)
			if path.IsAbs(name) {
				dir = "/"
				if boundary != "" && boundary != "/" {
					if name != boundary && !strings.HasPrefix(name, boundary+"/") {
						return "", scm.Entry{}, fs.ErrPermission
					}
					dir = boundary
					name = strings.TrimPrefix(name, boundary)
				}
			}
			if more {
				name += "/" + rest
			}
			continue
		}
		if !more {
			return next, entry, nil
		}
		if !entry.Mode.IsDir() {
			return "", scm.Entry{}, syscall.ENOTDIR
		}
		dir, name = next, rest
	}
}

func readTextFile(ctx context.Context, filesystem *vfs.FS, name string) ([]byte, error) {
	resolved, _, err := resolveTextPath(ctx, filesystem, name)
	if err != nil {
		return nil, err
	}
	return filesystem.ReadFile(ctx, resolved)
}
