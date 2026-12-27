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
	return resolveReadPath(ctx, filesystem, name, true)
}

// Listings can inspect the link itself at the last component, including a
// dangling link. A trailing slash makes the link a parent directory instead.
func listingPath(ctx context.Context, filesystem *vfs.FS, name string, followDir bool) (string, scm.Entry, error) {
	resolved, entry, err := resolveReadPath(ctx, filesystem, name, false)
	if err == nil && followDir && entry.Mode.Type() == fs.ModeSymlink {
		if target, dest, err := resolveTextPath(ctx, filesystem, name); err == nil && dest.Mode.IsDir() {
			return target, dest, nil
		}
	}
	return resolved, entry, err
}

func resolveReadPath(ctx context.Context, filesystem *vfs.FS, name string, followLast bool) (string, scm.Entry, error) {
	if name == "" {
		return "", scm.Entry{}, fs.ErrNotExist
	}
	entry, err := filesystem.Stat(ctx, name)
	if err == nil && (!followLast || entry.Mode.Type() != fs.ModeSymlink) {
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
		if entry.Mode.Type() == fs.ModeSymlink && (more || followLast) {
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
			// A recursive reader receives only the resolved directory. Do
			// not let a scratch link hand it a subtree spanning mounts.
			// An explicit file in the same scratch subtree is still fine.
			if hops > 0 && boundary == "" && entry.Mode.IsDir() {
				prefix := strings.TrimSuffix(next, "/") + "/"
				for mount := range filesystem.State.Mounts {
					if strings.HasPrefix(mount, prefix) {
						return "", scm.Entry{}, fs.ErrPermission
					}
				}
			}
			return next, entry, nil
		}
		if !entry.Mode.IsDir() {
			return "", scm.Entry{}, syscall.ENOTDIR
		}
		dir, name = next, rest
	}
}

func readTextFile(ctx context.Context, filesystem *vfs.FS, name string) ([]byte, error) {
	_, data, err := readResolvedTextFile(ctx, filesystem, name)
	return data, err
}

// Return the resolved virtual path with the data so a reader can compare
// its input with an open file without traversing a link or mount twice.
func readResolvedTextFile(ctx context.Context, filesystem *vfs.FS, name string) (string, []byte, error) {
	resolved, entry, err := resolveTextPath(ctx, filesystem, name)
	if err != nil {
		return "", nil, err
	}
	if entry.Mode.IsDir() {
		return "", nil, syscall.EISDIR
	}
	// Match input redirection's owner permission check on the resolved
	// regular file. Device reads such as /dev/null stay with the VFS.
	if entry.Mode.IsRegular() && entry.Mode.Perm()&0400 == 0 {
		return "", nil, fs.ErrPermission
	}
	data, err := filesystem.ReadFile(ctx, resolved)
	return filesystem.Abs(resolved), data, err
}
