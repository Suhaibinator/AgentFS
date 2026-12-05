package scm

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"testing"
)

func TestMemoryTags(t *testing.T) {
	ctx := context.Background()
	m := NewMemory()
	first, err := m.Seed("r", "main", map[string][]byte{"a": []byte("1")})
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.Publish(ctx, "r", "main", first, []Change{{Path: "a", Data: []byte("2")}}, "second")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		repo, name, commit string
		want               error
	}{
		{"missing", "v1", first, fs.ErrNotExist},
		{"r", "v1", "unknown", fs.ErrNotExist},
		{"r", "", first, fs.ErrInvalid},
		{"r", "bad name", first, fs.ErrInvalid},
		{"r", "v2", second, nil},
		{"r", "v1", first, nil},
		{"r", "v1", second, fs.ErrExist},
		// A tag can share a branch's name.
		{"r", "main", first, nil},
	} {
		if err := m.CreateTag(tc.repo, tc.name, tc.commit); !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
			t.Errorf("CreateTag(%q, %q) = %v, want %v", tc.repo, tc.name, err, tc.want)
		}
	}
	tags, err := m.Tags(ctx, "r")
	want := []Tag{{"main", first}, {"v1", first}, {"v2", second}}
	if err != nil || !slices.Equal(tags, want) {
		t.Fatalf("Tags = %v, %v", tags, err)
	}
	tags[0].Name = "changed"
	if again, _ := m.Tags(ctx, "r"); again[0].Name != "main" {
		t.Fatal("Tags returned an alias of provider state")
	}
	if _, err := m.Tags(ctx, "missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Tags of a missing repository: %v", err)
	}

	resolved := map[string]string{
		"HEAD": second, "": second, "main": second, "refs/heads/main": second,
		"refs/tags/main": first, "v1": first, "refs/tags/v2": second,
		first: first, first[:4]: first, second[:10]: second,
	}
	for ref, want := range resolved {
		if got, err := m.Resolve(ctx, "r", ref); err != nil || got != want {
			t.Errorf("Resolve(%q) = %q, %v; want %q", ref, got, err, want)
		}
	}
	for _, ref := range []string{"refs/heads/v1", "refs/tags/missing", "refs/remotes/origin/main", "tags/v1", first[:3], strings.ToUpper(first[:8]), "zzzz"} {
		if got, err := m.Resolve(ctx, "r", ref); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Resolve(%q) = %q, %v; want fs.ErrNotExist", ref, got, err)
		}
	}
}

func TestMemoryRejectsAmbiguousPrefix(t *testing.T) {
	ctx := context.Background()
	m := NewMemory()
	parent, err := m.Seed("r", "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{parent: true}
	// Publish commits until two share a four-digit prefix.
	var shared string
	for i := 0; shared == "" && i < 100000; i++ {
		id, err := m.Publish(ctx, "r", "main", parent, []Change{{Path: "f", Data: []byte{byte(i), byte(i >> 8), byte(i >> 16)}}}, "c")
		if err != nil {
			t.Fatal(err)
		}
		for other := range ids {
			if other[:4] == id[:4] {
				shared = id[:4]
			}
		}
		ids[id] = true
		parent = id
	}
	if shared == "" {
		t.Fatal("no shared prefix found")
	}
	if got, err := m.Resolve(ctx, "r", shared); !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("Resolve(%q) = %q, %v; want an ambiguity error", shared, got, err)
	}
}

type plainProvider struct{ Provider }

func TestListTagsRequiresTagLister(t *testing.T) {
	ctx := context.Background()
	if _, err := ListTags(ctx, plainProvider{NewMemory()}, "r"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("ListTags without TagLister: %v", err)
	}
	m := NewMemory()
	id, err := m.Seed("r", "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.CreateTag("r", "v1", id); err != nil {
		t.Fatal(err)
	}
	allow := func(context.Context, string) error { return nil }
	cached := NewCache(m, 1024, allow)
	if tags, err := ListTags(ctx, cached, "r"); err != nil || !slices.Equal(tags, []Tag{{"v1", id}}) {
		t.Fatalf("cache Tags = %v, %v", tags, err)
	}
	if _, err := ListTags(ctx, NewCache(plainProvider{m}, 1024, allow), "r"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("cache over a provider without tags: %v", err)
	}
}

func TestValidTagName(t *testing.T) {
	// Git accepts "@" as a tag name; "refs/tags/@" is unambiguous.
	for _, name := range []string{"v1.0", "release/2024", "V0.9", "v2.0-rc1", "a@b", "café", "x.lockx", "@", "origin/t", strings.Repeat("x", 1024)} {
		if !ValidTagName(name) {
			t.Errorf("ValidTagName(%q) = false", name)
		}
	}
	// C1 controls, invalid UTF-8 and names longer than a detached HEAD label
	// are valid in git but cannot be shown or recorded safely.
	for _, name := range []string{"", "-v1", "v\u0085x", "v\u009b31m", "v\xff", strings.Repeat("x", 1025), "/v1", "v1/", "v1.", "a..b", "a@{b", "a//b", ".hidden", "a/.b", "x.lock", "a/x.lock/b",
		"a b", "a~b", "a^b", "a:b", "a?b", "a*b", "a[b", `a\b`, "a\tb", "a\x7fb", "a\nb"} {
		if ValidTagName(name) {
			t.Errorf("ValidTagName(%q) = true", name)
		}
	}
}
