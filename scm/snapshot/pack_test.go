package snapshot

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
)

type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, syscall.ENOSPC }

func TestPackInterruptedPublication(t *testing.T) {
	dir := t.TempDir()
	d, err := NewDiskCache(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	scope, err := d.Scope("org", "provider")
	if err != nil {
		t.Fatal(err)
	}
	k := key{"repo", "commit"}
	name := scope.name(k)
	body := bytes.Repeat([]byte("x"), 128<<10)
	tree := &tree{key: k, dirs: map[string][]scm.TreeEntry{"": {{Name: "file", Mode: 0644, OID: "abcd"}}}, files: map[string][]byte{"file": body}}
	m, _, err := encodeManifest(t.Context(), name, tree)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePack(t.Context(), fullDisk{}, m); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("short write: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := writePack(ctx, io.Discard, m); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
	// Let the temporary file write succeed and fail the final rename.
	dest := filepath.Join(d.root.Name(), name)
	if err := os.Mkdir(dest, 0700); err != nil {
		t.Fatal(err)
	}
	if err := d.store(t.Context(), name, tree); err == nil {
		t.Fatal("rename succeeded unexpectedly")
	}
	files, err := os.ReadDir(d.root.Name())
	if err != nil || len(files) != 1 || !files[0].IsDir() || len(d.items) != 0 || d.used != 0 {
		t.Fatalf("orphaned state: %v %v, items %d bytes %d", files, err, len(d.items), d.used)
	}
}

func TestDiskCancelledWaiter(t *testing.T) {
	d, err := NewDiskCache(t.TempDir(), 1024)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	done, err := d.fill(t.Context(), "same")
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := d.fill(ctx, "same"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled waiter returned %v", err)
	}
}

func TestDiskUnlinkedReaderStillUsesBudget(t *testing.T) {
	d, err := NewDiskCache(t.TempDir(), 10)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.root.WriteFile("pack", []byte("1234567890"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := d.reserve(10); err != nil {
		t.Fatal(err)
	}
	d.add("pack", 10)
	item := d.items["pack"]
	release, err := item.acquire()
	if err != nil {
		t.Fatal(err)
	}
	if err := d.remove(item); err != nil {
		t.Fatal(err)
	}
	if err := d.reserve(1); err == nil {
		t.Fatal("allocated over budget with a descriptor still live")
	}
	release()
	if d.used != 0 {
		t.Fatalf("unreleased storage: %d", d.used)
	}
	if err := d.reserve(10); err != nil {
		t.Fatal(err)
	}
}
