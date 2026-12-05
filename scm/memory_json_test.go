package scm

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestMemoryJSONRoundTrip(t *testing.T) {
	ctx := context.Background()
	m := NewMemory()
	root, err := m.SeedFiles("r", "main", []Change{{Path: "a", Data: []byte("one")}, {Path: "bin/run", Data: []byte("#!"), Mode: 0o755}, {Path: "link", Data: []byte("a"), Mode: fs.ModeSymlink | 0o777}})
	if err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 12, 5, 10, 0, 0, 123, time.FixedZone("x", 3600))
	next, err := m.Publish(WithCommitTime(ctx, when), "r", "main", root, []Change{{Path: "a", Data: []byte("two")}}, "second")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.CreateBranch("r", "old", root); err != nil {
		t.Fatal(err)
	}
	if err := m.CreateTag("r", "v1", root); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Seed("other", "trunk", nil); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	restored := NewMemory()
	if err := json.Unmarshal(data, restored); err != nil {
		t.Fatal(err)
	}
	for _, check := range []func(*Memory) (any, error){
		func(p *Memory) (any, error) { return p.Log(ctx, "r", next, 10) },
		func(p *Memory) (any, error) { return p.Branches(ctx, "r") },
		func(p *Memory) (any, error) { return p.Tags(ctx, "r") },
		func(p *Memory) (any, error) { return p.ReadDir(ctx, "r", root, "") },
		func(p *Memory) (any, error) { return p.ReadFile(ctx, "r", next, "a") },
		func(p *Memory) (any, error) { return p.Resolve(ctx, "other", "HEAD") },
	} {
		want, wantErr := check(m)
		got, err := check(restored)
		if !reflect.DeepEqual(got, want) || err != nil || wantErr != nil {
			t.Fatalf("restored %v, %v; want %v, %v", got, err, want, wantErr)
		}
	}
	// Publishing continues from the restored branch tip.
	if _, err := restored.Publish(ctx, "r", "main", next, []Change{{Path: "b"}}, "third"); err != nil {
		t.Fatal(err)
	}

	tampered := strings.Replace(string(data), `"message":"second"`, `"message":"forged"`, 1)
	if err := json.Unmarshal([]byte(tampered), NewMemory()); !errors.Is(err, fs.ErrInvalid) {
		t.Fatalf("tampered commit: %v", err)
	}
	for _, bad := range []string{`{}`, `{"repositories":{"r":{"head":"main","commits":{}}}}`, `{"repositories":{},"blobs":{"00":"AA=="}}`} {
		if err := json.Unmarshal([]byte(bad), NewMemory()); err == nil {
			t.Fatalf("Unmarshal(%s) succeeded", bad)
		}
	}
}
