package vfs

import (
	"context"
	"errors"
	"io/fs"
	"path"
	"strings"
)

func (f *FS) WriteFile(ctx context.Context, p string, data []byte) error {
	return f.writeFile(ctx, p, data, 0644, true)
}

// WriteFileMode creates or replaces a regular file using the supplied permissions.
func (f *FS) WriteFileMode(ctx context.Context, p string, data []byte, mode fs.FileMode) error {
	if !mode.IsRegular() {
		return pathErr("write", p, fs.ErrInvalid)
	}
	return f.writeFile(ctx, p, data, mode.Perm(), false)
}

func (f *FS) writeFile(ctx context.Context, p string, data []byte, mode fs.FileMode, preserve bool) error {
	a, err := f.checkedPath(ctx, p)
	if err != nil {
		return err
	}
	if err := f.requireDir(ctx, path.Dir(a)); err != nil {
		return err
	}
	current, err := f.Stat(ctx, a)
	switch {
	case err == nil:
		if !current.Mode.IsRegular() {
			return pathErr("write", a, errors.New("not a regular file"))
		}
		if preserve {
			mode = current.Mode.Perm()
		}
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	f.State.Overlay[a] = Node{Kind: File, Ref: f.State.storeBlob(data), Mode: mode}
	return nil
}

func (f *FS) Mkdir(ctx context.Context, p string, parents bool) error {
	a, err := f.checkedPath(ctx, p)
	if err != nil {
		return err
	}
	var missing []string
	for dir := a; ; dir = path.Dir(dir) {
		e, err := f.Stat(ctx, dir)
		if err == nil {
			if dir == a && !parents {
				return pathErr("mkdir", a, fs.ErrExist)
			}
			if !e.Mode.IsDir() {
				return pathErr("mkdir", dir, errors.New("not a directory"))
			}
			break
		}
		if !errors.Is(err, fs.ErrNotExist) || (!parents && dir != a) {
			return err
		}
		missing = append(missing, dir)
	}
	for _, dir := range missing {
		f.State.Overlay[dir] = Node{Kind: Dir, Mode: fs.ModeDir | 0755}
	}
	return nil
}

// Remove walks metadata before changing the overlay so provider errors or
// cancellation leave the entire tree intact. Recursive removal records each
// tracked path, allowing later mkdir to recreate an empty directory and git
// add to stage the underlying file removals independently.
func (f *FS) Remove(ctx context.Context, p string, recursive bool) error {
	a, err := f.checkedPath(ctx, p)
	if err != nil {
		return err
	}
	if f.mountDir(a) {
		return pathErr("remove", a, errors.New("directory contains a mount or is the workspace root"))
	}
	if a == f.State.Cwd || strings.HasPrefix(f.State.Cwd, dirPrefix(a)) {
		return pathErr("remove", a, errors.New("directory contains the working directory"))
	}
	stack := []string{a}
	tracked := make(map[string]bool)
	for len(stack) > 0 {
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		entry, err := f.Stat(ctx, current)
		if err != nil {
			return err
		}
		if entry.Mode.IsDir() {
			if !recursive {
				return pathErr("remove", current, errors.New("is a directory"))
			}
			children, err := f.ReadDir(ctx, current)
			if err != nil {
				return err
			}
			for _, child := range children {
				stack = append(stack, path.Join(current, child.Name))
			}
		}
		_, err = f.BaseStat(ctx, current)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		tracked[current] = err == nil || f.State.Index[current].Kind == File
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for p, exists := range tracked {
		if exists {
			f.State.Overlay[p] = Node{Kind: Delete}
		} else {
			delete(f.State.Overlay, p)
		}
	}
	return nil
}
