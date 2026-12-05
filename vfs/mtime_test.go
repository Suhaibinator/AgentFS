package vfs_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

func TestVirtualModificationTimes(t *testing.T) {
	ctx := t.Context()
	repo := scm.NewMemory()
	commit, err := repo.Seed("workspace", "main", map[string][]byte{"mounted": []byte("original")})
	if err != nil {
		t.Fatal(err)
	}
	providers := map[string]scm.Provider{"memory": repo}
	state := vfs.NewState()
	state.Mounts["/repo"] = vfs.Mount{Provider: "memory", Repository: "workspace", Commit: commit}
	workspace, err := vfs.Open(state, providers)
	if err != nil {
		t.Fatal(err)
	}
	readTime := func(name string) time.Time {
		t.Helper()
		stamp, err := workspace.ModTime(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		return stamp
	}
	write := func(name string) {
		t.Helper()
		if err := workspace.WriteFile(ctx, name, []byte("content")); err != nil {
			t.Fatal(err)
		}
	}

	if mounted := readTime("/repo/mounted"); !mounted.IsZero() {
		t.Fatalf("untouched mounted time = %v, want baseline", mounted)
	}
	write("/repo/older")
	older := readTime("/repo/older")
	if dir := readTime("/repo"); !dir.Equal(older) {
		t.Fatalf("creation did not modify parent time: %v, want %v", dir, older)
	}
	write("/repo/newer")
	newer := readTime("/repo/newer")
	if !newer.After(older) {
		t.Fatalf("second write time %v must be after %v", newer, older)
	}
	write("/repo/older")
	if rewritten := readTime("/repo/older"); !rewritten.After(newer) {
		t.Fatalf("rewrite with unchanged contents time = %v, want after %v", rewritten, newer)
	}
	if dir := readTime("/repo"); !dir.Equal(newer) {
		t.Fatalf("file rewrite changed parent time: %v, want %v", dir, newer)
	}

	encoded, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	var restored vfs.State
	if err := json.Unmarshal(encoded, &restored); err != nil {
		t.Fatal(err)
	}
	workspace, err = vfs.Open(&restored, providers)
	if err != nil {
		t.Fatal(err)
	}
	if got := readTime("/repo/newer"); !got.Equal(newer) {
		t.Fatalf("reopened time = %v, want %v", got, newer)
	}
	write("/repo/latest")
	if latest := readTime("/repo/latest"); !latest.After(newer) {
		t.Fatalf("write after reopen = %v, want after %v", latest, newer)
	}
	if err := workspace.Remove(ctx, "/repo/newer", false); err != nil {
		t.Fatal(err)
	}
	if _, err := workspace.ModTime(ctx, "/repo/newer"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("time for removed file: %v", err)
	}
	if _, found := workspace.State.Modified["/repo/newer"]; found {
		t.Fatal("removed entry retained modification metadata")
	}
}

func TestVirtualModificationTimesRollbackAndClone(t *testing.T) {
	ctx := t.Context()
	workspace, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := workspace.WriteFile(ctx, "/blocked", nil); err != nil {
		t.Fatal(err)
	}
	before := workspace.State.Clone()
	if err := workspace.Mkdir(ctx, "/temp/../blocked/dir", true); err == nil {
		t.Fatal("mkdir below regular file succeeded")
	}
	if workspace.State.ModificationClock != before.ModificationClock || len(workspace.State.Modified) != len(before.Modified) {
		t.Fatal("failed mkdir changed modification metadata")
	}
	if _, err := workspace.ModTime(ctx, "/temp"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("failed mkdir created a directory: %v", err)
	}
	if err := workspace.Mkdir(ctx, "/temp", true); err != nil {
		t.Fatal(err)
	}
	if _, exists := before.Modified["/temp"]; exists {
		t.Fatal("state clone shares the modification map")
	}
}

func TestTouchMountedEntryDoesNotCopyContent(t *testing.T) {
	ctx := t.Context()
	repo := scm.NewMemory()
	commit, err := repo.Seed("workspace", "main", map[string][]byte{"file": []byte("original")})
	if err != nil {
		t.Fatal(err)
	}
	state := vfs.NewState()
	state.Mounts["/repo"] = vfs.Mount{Provider: "memory", Repository: "workspace", Commit: commit}
	workspace, err := vfs.Open(state, map[string]scm.Provider{"memory": repo})
	if err != nil {
		t.Fatal(err)
	}
	if err := workspace.Touch(ctx, "/repo/file", true); err != nil {
		t.Fatal(err)
	}
	stamp, err := workspace.ModTime(ctx, "/repo/file")
	if err != nil || stamp.IsZero() {
		t.Fatalf("mounted entry was not touched: %v, error %v", stamp, err)
	}
	if len(state.Overlay) != 0 || len(state.Blobs) != 0 {
		t.Fatalf("touch copied mounted content: overlay %v, blobs %d", state.Overlay, len(state.Blobs))
	}
	data, err := repo.ReadFile(ctx, "workspace", commit, "file")
	if err != nil || string(data) != "original" {
		t.Fatalf("touch changed mounted content: %q, error %v", data, err)
	}
}
