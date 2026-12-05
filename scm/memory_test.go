package scm

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestMemorySnapshot(t *testing.T) {
	ctx := context.Background()
	m := NewMemory()
	body := []byte("first")
	parent, err := m.Seed("org/repo", "main", map[string][]byte{"a": body, "src/x": {0}, "src/sub/y": {1}})
	if err != nil {
		t.Fatal(err)
	}
	body[0] = 0
	if err := m.CreateBranch("org/repo", "save", parent); err != nil {
		t.Fatal(err)
	}
	data := []byte("second")
	next, err := m.Publish(ctx, "org/repo", "main", parent, []Change{
		{Path: "a", Delete: true}, {Path: "a/b", Data: data, Mode: 0o755},
	}, "change file into a directory")
	if err != nil {
		t.Fatal(err)
	}
	data[0] = 0
	for _, c := range []struct{ id, path, want string }{{parent, "a", "first"}, {next, "a/b", "second"}} {
		got, err := m.ReadFile(ctx, "org/repo", c.id, c.path)
		if string(got) != c.want || err != nil {
			t.Fatalf("ReadFile(%q): got %q, %v", c.path, got, err)
		}
		got[0] = 0
		got, _ = m.ReadFile(ctx, "org/repo", c.id, c.path)
		if string(got) != c.want {
			t.Fatalf("returned file aliases snapshot: %q", got)
		}
	}
	items, err := m.ReadDir(ctx, "org/repo", next, "src")
	if err != nil || !slices.Equal(items, []Entry{{"sub", fs.ModeDir | 0o755}, {"x", 0o644}}) {
		t.Fatalf("ReadDir: got %v, %v", items, err)
	}
	items, err = m.ReadDir(ctx, "org/repo", next, "a")
	if err != nil || !slices.Equal(items, []Entry{{"b", 0o755}}) {
		t.Fatalf("ReadDir a: got %v, %v", items, err)
	}
	log, err := m.Log(ctx, "org/repo", next, 2)
	if err != nil || len(log) != 2 || log[0].ID != next || log[0].Parents[0] != parent || log[1].ID != parent {
		t.Fatalf("Log: got %v, %v", log, err)
	}
	for ref, want := range map[string]string{"main": next, "HEAD": next, next: next, "save": parent} {
		if got, err := m.Resolve(ctx, "org/repo", ref); err != nil || got != want {
			t.Fatalf("Resolve(%q): got %v, %v", ref, got, err)
		}
	}
}

func TestMemoryConcurrentPublish(t *testing.T) {
	m := NewMemory()
	base, err := m.Seed("r", "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, name := range []string{"one", "two"} {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			<-start
			_, err := m.Publish(context.Background(), "r", "main", base, []Change{{Path: name}}, "add "+name)
			results <- err
		}(name)
	}
	close(start)
	wg.Wait()
	close(results)
	var conflicts int
	for err := range results {
		switch {
		case errors.Is(err, ErrConflict):
			conflicts++
		case err != nil:
			t.Fatal(err)
		}
	}
	if conflicts != 1 {
		t.Fatalf("got %d concurrent conflicts", conflicts)
	}
}

func TestMemoryReplaysPublishedPrefix(t *testing.T) {
	ctx := WithCommitTime(context.Background(), time.Unix(101, 0))
	m := NewMemory()
	base, err := m.Seed("r", "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	changes := []Change{{Path: "x", Data: []byte("one")}}
	first, err := m.Publish(ctx, "r", "main", base, changes, "first")
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.Publish(ctx, "r", "main", first, []Change{{Path: "y"}}, "second")
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := m.Publish(ctx, "r", "main", base, changes, "first"); err != nil || replay != first {
		t.Fatalf("replay: %q, %v", replay, err)
	}
	if tip, err := m.Resolve(ctx, "r", "main"); err != nil || tip != second {
		t.Fatalf("tip after replay: %q, %v", tip, err)
	}
	different := WithCommitTime(ctx, time.Unix(102, 0))
	if _, err := m.Publish(different, "r", "main", base, changes, "first"); !errors.Is(err, ErrConflict) {
		t.Fatalf("distinct timestamp must conflict: %v", err)
	}
}

func TestMemorySeedFiles(t *testing.T) {
	ctx := context.Background()
	files := []Change{{Path: "run.sh", Data: []byte("#!/bin/sh\n"), Mode: 0o755}, {Path: "doc/a", Data: []byte("a")}}
	first, err := NewMemory().SeedFiles("r", "main", files)
	if err != nil {
		t.Fatal(err)
	}
	m := NewMemory()
	again, err := m.SeedFiles("r", "main", slices.Clone(files))
	if err != nil || again != first {
		t.Fatalf("reseeded commit = %q, %v; want %q", again, err, first)
	}
	items, err := m.ReadDir(ctx, "r", again, "")
	if err != nil || !slices.Equal(items, []Entry{{"doc", fs.ModeDir | 0o755}, {"run.sh", 0o755}}) {
		t.Fatalf("ReadDir: got %v, %v", items, err)
	}
	plain, err := NewMemory().Seed("r", "main", map[string][]byte{"doc/a": []byte("a")})
	if err != nil {
		t.Fatal(err)
	}
	if same, err := NewMemory().SeedFiles("r", "main", files[1:]); err != nil || same != plain {
		t.Fatalf("SeedFiles with default modes = %q, %v; want Seed's %q", same, err, plain)
	}
	for _, bad := range [][]Change{
		{{Path: "a", Delete: true}},
		{{Path: "a", Mode: fs.ModeDir | 0o755}},
		{{Path: "a"}, {Path: "a"}},
	} {
		if _, err := NewMemory().SeedFiles("r", "main", bad); !errors.Is(err, fs.ErrInvalid) {
			t.Fatalf("SeedFiles(%v) error = %v, want ErrInvalid", bad, err)
		}
	}
}
