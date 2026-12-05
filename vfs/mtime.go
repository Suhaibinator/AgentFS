package vfs

import (
	"context"
	"errors"
	"math"
	"time"
)

// ModTime returns a logical modification time used for comparing workspace
// paths. Immutable Git entries and older snapshots without modification times
// have the same zero-time baseline.
func (f *FS) ModTime(ctx context.Context, p string) (time.Time, error) {
	if _, err := f.Stat(ctx, p); err != nil {
		return time.Time{}, err
	}
	if stamp := f.State.Modified[f.Abs(p)]; stamp != 0 {
		return time.Unix(0, stamp).UTC(), nil
	}
	return time.Time{}, nil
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
