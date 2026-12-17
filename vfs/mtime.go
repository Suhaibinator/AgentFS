package vfs

import (
	"context"
	"errors"
	"io/fs"
	"math"
	"path"
	"time"
)

// ModTime returns a logical modification time used for comparing workspace
// paths. Immutable Git entries and paths without a recorded modification,
// such as those in a host's initial state, have the same zero-time baseline.
func (f *FS) ModTime(ctx context.Context, p string) (time.Time, error) {
	if _, err := f.Stat(ctx, p); err != nil {
		return time.Time{}, err
	}
	if stamp := f.State.Modified[f.Abs(p)]; stamp != 0 {
		return time.Unix(0, stamp).UTC(), nil
	}
	return time.Time{}, nil
}

// Touch advances the logical modification time of a file or directory. If
// create is true, it creates a missing path as an empty regular file.
func (f *FS) Touch(ctx context.Context, p string, create bool) error {
	entry, err := f.Stat(ctx, p)
	missing := errors.Is(err, fs.ErrNotExist)
	if err != nil && !missing {
		return err
	}
	a := f.Abs(p)
	// A missing component before ".." stops lookup. Inspect ancestors
	// of that component before any later ".." can erase it.
	if failed, ok := err.(*fs.PathError); missing && ok {
		a = f.Abs(failed.Path)
	}
	if inDeviceDir(a) {
		if missing && !create {
			return nil
		}
		return pathErr("touch", p, errDeviceReserved)
	}
	if missing {
		// Stat reports a missing descendant even when an ancestor is a
		// file. Check its ancestors so -c still rejects that path.
		for parent := path.Dir(a); parent != "/"; parent = path.Dir(parent) {
			if err := f.requireDir(ctx, parent); !errors.Is(err, fs.ErrNotExist) {
				if err != nil {
					return err
				}
				break
			}
		}
		if !create {
			return nil
		}
		if directoryOperand(p) {
			return pathErr("touch", p, fs.ErrNotExist)
		}
		return f.WriteFile(ctx, p, nil)
	}
	if !entry.Mode.IsRegular() && !entry.Mode.IsDir() {
		return pathErr("touch", p, errors.New("unsupported file type"))
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := f.State.recordModification(a); err != nil {
		return pathErr("touch", p, err)
	}
	return nil
}

// PreserveModTime gives a copied entry the modification time of its source.
// Both paths have already been validated by the copy. This is used for moves,
// whose entries keep their modification times after changing names.
func (f *FS) PreserveModTime(source, target string) {
	source, target = f.Abs(source), f.Abs(target)
	if stamp := f.State.Modified[source]; stamp != 0 {
		f.State.Modified[target] = stamp
	} else {
		delete(f.State.Modified, target)
	}
}

func (s *State) recordModification(paths ...string) error {
	if s.ModificationClock == math.MaxInt64 {
		return errors.New("virtual modification clock exhausted")
	}
	s.ModificationClock++
	if s.Modified == nil {
		s.Modified = make(map[string]int64, len(paths))
	}
	for _, p := range paths {
		s.Modified[p] = s.ModificationClock
	}
	return nil
}
