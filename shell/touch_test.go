package shell

import (
	"errors"
	"io/fs"
	"strings"
	"testing"
)

func TestTouchVirtualMetadata(t *testing.T) {
	workspace := syntaxWorkspace(t)
	ctx := t.Context()
	original := []byte("keep me\n")
	if err := workspace.WriteFileMode(ctx, "a.txt", original, 0751); err != nil {
		t.Fatal(err)
	}
	before, err := workspace.ModTime(ctx, "a.txt")
	if err != nil {
		t.Fatal(err)
	}
	status, out, diagnostic := runScript(t, workspace, "touch stamp; touch a.txt dir; find a.txt dir -newer stamp")
	if status != 0 || out != "a.txt\ndir\n" || diagnostic != "" {
		t.Fatalf("status %d, stdout %q, stderr %q", status, out, diagnostic)
	}
	entry, err := workspace.Stat(ctx, "a.txt")
	if err != nil || entry.Mode != 0751 {
		t.Fatalf("touch changed file mode: %v, error %v", entry.Mode, err)
	}
	data, err := workspace.ReadFile(ctx, "a.txt")
	if err != nil || string(data) != string(original) {
		t.Fatalf("touch changed file data: %q, error %v", data, err)
	}
	after, err := workspace.ModTime(ctx, "a.txt")
	if err != nil || !after.After(before) {
		t.Fatalf("touch changed modification time from %v to %v, error %v", before, after, err)
	}
}

func TestTouchStandardOutput(t *testing.T) {
	ws := syntaxWorkspace(t)
	status, out, diag := runScript(t, ws, "{ touch stamp; touch -; } >>a.txt; find a.txt -newer stamp; cat a.txt")
	if status != 0 || out != "a.txt\nalpha\n" || diag != "" {
		t.Fatalf("status %d, stdout %q, stderr %q", status, out, diag)
	}
	if _, err := ws.Stat(t.Context(), "-"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("literal dash after touch -: %v", err)
	}
}

func TestTouchPathErrors(t *testing.T) {
	workspace := syntaxWorkspace(t)
	ctx := t.Context()
	if err := workspace.WriteLink(ctx, "alias", []byte("a.txt"), fs.ModeSymlink|0777); err != nil {
		t.Fatal(err)
	}

	status, out, diagnostic := runScript(t, workspace, "touch /dev/new alias alias/child missing/item second")
	if status != 1 || out != "" || !strings.Contains(diagnostic, "read-only") ||
		!strings.Contains(diagnostic, "unsupported file type") ||
		!strings.Contains(diagnostic, "Not a directory") ||
		!strings.Contains(diagnostic, "No such file or directory") {
		t.Fatalf("status %d, stdout %q, stderr %q", status, out, diagnostic)
	}
	if data, err := workspace.ReadFile(ctx, "second"); err != nil || len(data) != 0 {
		t.Fatalf("touch skipped following operand: %q, error %v", data, err)
	}
	if _, err := workspace.Stat(ctx, "/dev/new"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("touch wrote to the reserved virtual device directory: %v", err)
	}

	before := workspace.State.ModificationClock
	status, out, diagnostic = runScript(t, workspace, "touch --no-create missing/item absent")
	if status != 0 || out != "" || diagnostic != "" || workspace.State.ModificationClock != before {
		t.Fatalf("no-create: status %d, stdout %q, stderr %q, clock advanced %v", status, out, diagnostic, workspace.State.ModificationClock != before)
	}
}

func TestTouchRejectsExplicitTimes(t *testing.T) {
	for _, option := range []string{"-a", "-m", "-A 10", "-d now", "-t 202001010000", "-r a.txt", "--reference=a.txt", "--date=now", "--time=atime"} {
		t.Run(option, func(t *testing.T) {
			workspace := syntaxWorkspace(t)
			before := workspace.State.ModificationClock
			status, out, diagnostic := runScript(t, workspace, "touch new "+option)
			if status != 1 || out != "" || !strings.Contains(diagnostic, "virtual modification clock") || workspace.State.ModificationClock != before {
				t.Fatalf("status %d, stdout %q, stderr %q, clock advanced %v", status, out, diagnostic, workspace.State.ModificationClock != before)
			}
		})
	}
}
