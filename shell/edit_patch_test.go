package shell

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/vfs"
)

func TestApplyPatchHunks(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		patch []string
		want  string
	}{
		{"preserves final newline", "a\nb\n", []string{"@@", " a", "-b", "+B"}, "a\nB\n"},
		{"preserves missing final newline", "a\nb", []string{"@@", "-b", "+B"}, "a\nB"},
		{"applies after anchor", "a\nb\nanchor\nb\n", []string{"@@ anchor", "-b", "+B"}, "a\nb\nanchor\nB\n"},
		{"matches end of file", "a\nb\na\n", []string{"@@", "-a", "+A", "*** End of File"}, "a\nb\nA\n"},
		{"matches successive hunks", "a\nb\na\n", []string{"@@", "-a", "+A", "@@", "-a", "+A"}, "A\nb\nA\n"},
		{"appends to empty file", "", []string{"@@", "+content"}, "content\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := applyPatchHunks(tc.input, tc.patch)
			if err != nil || got != tc.want {
				t.Fatalf("applyPatchHunks() = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestApplyPatchHunksRejectsMissingEOFFit(t *testing.T) {
	if _, err := applyPatchHunks("a\nb\n", []string{"@@", "-a", "+A", "*** End of File"}); err == nil {
		t.Fatal("patch matched an interior line marked as end of file")
	}
}

func TestApplyPatchEditsAreAtomic(t *testing.T) {
	ctx := context.Background()
	filesystem := &vfs.FS{State: vfs.NewState()}
	call := &Call{FS: filesystem, Stdin: strings.NewReader(
		"*** Begin Patch\n*** Add File: dir/file\n+original\n*** End Patch\n",
	)}
	if err := applyPatch(ctx, call); err != nil {
		t.Fatal(err)
	}
	call.Args = []string{"*** Begin Patch\n*** Update File: dir/file\n*** Move to: moved\n@@\n-original\n+updated\n*** Delete File: missing\n*** End Patch"}
	if err := applyPatch(ctx, call); err == nil {
		t.Fatal("patch succeeded after an operation failed")
	}
	if data, err := filesystem.ReadFile(ctx, "dir/file"); err != nil || string(data) != "original\n" {
		t.Fatalf("original file = %q, %v", data, err)
	}
	if _, err := filesystem.Stat(ctx, "moved"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("move target stat = %v; want missing", err)
	}
	call.Args[0] = strings.Replace(call.Args[0], "*** Delete File: missing\n", "", 1)
	if err := applyPatch(ctx, call); err != nil {
		t.Fatal(err)
	}
	if _, err := filesystem.Stat(ctx, "dir/file"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("original file stat = %v; want missing", err)
	}
	if data, err := filesystem.ReadFile(ctx, "moved"); err != nil || string(data) != "updated\n" {
		t.Fatalf("moved file = %q, %v", data, err)
	}
}
