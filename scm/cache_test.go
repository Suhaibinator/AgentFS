package scm

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"testing"
)

type countingSource struct {
	Provider
	files int
	dirs  int
}

func (s *countingSource) ReadFile(_ context.Context, _, commit, name string) ([]byte, error) {
	s.files++
	return []byte(commit + "/" + name), nil
}

func (s *countingSource) ReadDir(context.Context, string, string, string) ([]Entry, error) {
	s.dirs++
	return []Entry{{Name: "file", Mode: 0644}}, nil
}

func TestCacheAuthorizationAndIsolation(t *testing.T) {
	source := new(countingSource)
	allowed, checks := true, 0
	provider := NewCache(source, 4096, func(_ context.Context, repo string) error {
		checks++
		if repo != "repo" || !allowed {
			return fs.ErrPermission
		}
		return nil
	})
	ctx := context.Background()
	for range 3 {
		file, err := provider.ReadFile(ctx, "repo", "sha", "file")
		if err != nil || string(file) != "sha/file" {
			t.Fatalf("read file: %q, %v", file, err)
		}
		file[0] = '!'
		entries, err := provider.ReadDir(ctx, "repo", "sha", "")
		if err != nil || !slices.Equal(entries, []Entry{{Name: "file", Mode: 0644}}) {
			t.Fatalf("read dir: %v, %v", entries, err)
		}
		entries[0].Name = "modified"
	}
	allowed = false
	if _, err := provider.ReadFile(ctx, "repo", "sha", "file"); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("revoked file access: %v", err)
	}
	if _, err := provider.ReadDir(ctx, "repo", "sha", ""); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("revoked directory access: %v", err)
	}
	if source.files != 1 || source.dirs != 1 || checks != 8 {
		t.Fatalf("file reads %d, directory reads %d, access checks %d", source.files, source.dirs, checks)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := provider.ReadFile(canceled, "repo", "sha", "file"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read: %v", err)
	}
}

func TestCacheEvictsAndSeparatesPinnedRevisions(t *testing.T) {
	ctx := context.Background()
	source := new(countingSource)
	// The budget fits two file entries.
	provider := NewCache(source, 700, func(context.Context, string) error { return nil })
	for _, revision := range []string{"a", "b", "a", "c", "a", "b"} {
		file, err := provider.ReadFile(ctx, "repo", revision, "file")
		if err != nil || string(file) != revision+"/file" {
			t.Fatalf("read revision %s: %q, %v", revision, file, err)
		}
	}
	if source.files != 4 {
		t.Fatalf("provider read %d files, want 4", source.files)
	}
}
