package vfs

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"path"
	"strings"
	"syscall"
)

type writeKind uint8

const (
	replaceEntry writeKind = iota
	writeContents
	flushContents
)

func (f *FS) WriteFile(ctx context.Context, p string, data []byte) error {
	return f.writeFile(ctx, p, data, 0644, writeContents)
}

// FlushBufferedWrite commits the contents of an existing regular file
// whose modification time was already recorded with Touch at write time.
// Closing a descriptor must neither create a file nor advance its time.
func (f *FS) FlushBufferedWrite(ctx context.Context, p string, data []byte) error {
	return f.writeFile(ctx, p, data, 0, flushContents)
}

// WriteFileMode creates or replaces a regular file using the supplied permissions.
func (f *FS) WriteFileMode(ctx context.Context, p string, data []byte, mode fs.FileMode) error {
	if !mode.IsRegular() {
		return pathErr("write", p, fs.ErrInvalid)
	}
	return f.writeFile(ctx, p, data, mode.Perm(), replaceEntry)
}

// WriteLink stores the link target as a Git blob without resolving it.
func (f *FS) WriteLink(ctx context.Context, p string, data []byte, mode fs.FileMode) error {
	if mode.Type() != fs.ModeSymlink {
		return pathErr("write link", p, fs.ErrInvalid)
	}
	return f.writeFile(ctx, p, data, fs.ModeSymlink|mode.Perm(), replaceEntry)
}

func (f *FS) writeFile(ctx context.Context, p string, data []byte, mode fs.FileMode, kind writeKind) error {
	a, err := f.checkedPath(ctx, p, true)
	if err != nil {
		return err
	}
	if directoryOperand(p) {
		return pathErr("write", p, errors.New("not a regular file path"))
	}
	if a == NullDevice && mode.Type() == 0 {
		return nil
	}
	if inDeviceDir(a) {
		return pathErr("write", a, errDeviceReserved)
	}
	if err := f.requireDir(ctx, path.Dir(a)); err != nil {
		return err
	}
	current, err := f.Stat(ctx, a)
	switch {
	case err == nil:
		if current.Mode.IsDir() {
			return pathErr("write", a, syscall.EISDIR)
		}
		if !current.Mode.IsRegular() && !(mode.Type() == fs.ModeSymlink && current.Mode.Type() == fs.ModeSymlink) {
			return pathErr("write", a, errors.New("unsupported destination file type"))
		}
		if kind != replaceEntry {
			mode = current.Mode.Perm()
		}
	case kind == flushContents || !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if kind != flushContents {
		modified := []string{a}
		if errors.Is(err, fs.ErrNotExist) {
			modified = append(modified, path.Dir(a))
		}
		if err := f.State.recordModification(modified...); err != nil {
			return pathErr("write", a, err)
		}
	}
	// Existing file entries keep the same path. Readers fetch their
	// current metadata and blob references directly from the layer.
	if f.State.Overlay[a].Kind != File {
		f.State.InvalidateSearchIndexes()
	}
	f.State.Overlay[a] = Node{Kind: File, Ref: f.State.storeBlob(data), Mode: mode}
	return nil
}

func (f *FS) Mkdir(ctx context.Context, p string, parents bool) error {
	if !parents || !strings.Contains(p, "..") {
		a, err := f.checkedPath(ctx, p, true)
		if err != nil {
			return err
		}
		if !parents && path.Base(p) == "." {
			if err := f.requireDir(ctx, p); err != nil {
				return err
			}
			return pathErr("mkdir", p, fs.ErrExist)
		}
		return f.mkdirPath(ctx, a, parents)
	}
	a, err := f.absolutePath(ctx, p)
	if err != nil {
		return err
	}
	staged := *f
	state := *f.State
	state.Overlay = maps.Clone(state.Overlay)
	state.Modified = maps.Clone(state.Modified)
	staged.State = &state
	if err := f.checkParentTraversal(p, func(dir string) error {
		return staged.mkdirPath(ctx, dir, true)
	}); err != nil {
		return err
	}
	if err := staged.mkdirPath(ctx, a, true); err != nil {
		return err
	}
	f.State.InvalidateSearchIndexes()
	f.State.Overlay = state.Overlay
	f.State.Modified = state.Modified
	f.State.ModificationClock = state.ModificationClock
	return nil
}

func (f *FS) mkdirPath(ctx context.Context, a string, parents bool) error {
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
		if inDeviceDir(dir) {
			return pathErr("mkdir", dir, errDeviceReserved)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	parent := path.Dir(missing[len(missing)-1])
	if err := f.State.recordModification(append(missing, parent)...); err != nil {
		return pathErr("mkdir", a, err)
	}
	f.State.InvalidateSearchIndexes()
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
	a, err := f.checkedPath(ctx, p, true)
	if err != nil {
		return err
	}
	if f.mountDir(a) {
		return pathErr("remove", a, errors.New("directory contains a mount or is the workspace root"))
	}
	if inDeviceDir(a) {
		return pathErr("remove", a, errDeviceReserved)
	}
	if a == f.State.Cwd || strings.HasPrefix(f.State.Cwd, dirPrefix(a)) {
		return pathErr("remove", a, errors.New("directory contains the working directory"))
	}
	if directoryOperand(p) {
		if err := f.requireDir(ctx, p); err != nil {
			return err
		}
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
				return pathErr("remove", current, syscall.EISDIR)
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
	if err := f.State.recordModification(path.Dir(a)); err != nil {
		return pathErr("remove", a, err)
	}
	f.State.InvalidateSearchIndexes()
	for p, exists := range tracked {
		delete(f.State.Modified, p)
		if exists {
			f.State.Overlay[p] = Node{Kind: Delete}
		} else {
			delete(f.State.Overlay, p)
		}
	}
	return nil
}
