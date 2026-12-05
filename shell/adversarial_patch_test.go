package shell

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/vfs"
)

// patchWorkspace returns a scratch workspace holding the given files.
func patchWorkspace(t *testing.T, files map[string]string, modes map[string]fs.FileMode) *vfs.FS {
	t.Helper()
	ctx := context.Background()
	filesystem := &vfs.FS{State: vfs.NewState()}
	for name, data := range files {
		mode := fs.FileMode(0o644)
		if m, ok := modes[name]; ok {
			mode = m
		}
		if i := strings.LastIndex(name, "/"); i > 0 {
			if err := filesystem.Mkdir(ctx, name[:i], true); err != nil {
				t.Fatal(err)
			}
		}
		if err := filesystem.WriteFileMode(ctx, name, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
	}
	return filesystem
}

// runPatch applies a patch through the shell, as an agent does.
func runPatch(t *testing.T, filesystem *vfs.FS, patch string) (int, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	status, err := New().Run(context.Background(), filesystem, "apply_patch <<'PATCH'\n"+patch+"PATCH\n", &stdout, &stderr)
	if err != nil {
		t.Fatalf("apply_patch: %v", err)
	}
	return status, stderr.String()
}

func requireFile(t *testing.T, filesystem *vfs.FS, name, want string, mode fs.FileMode) {
	t.Helper()
	ctx := context.Background()
	data, err := filesystem.ReadFile(ctx, name)
	if err != nil || string(data) != want {
		t.Errorf("%s = %q, %v; want %q", name, data, err, want)
		return
	}
	entry, err := filesystem.Stat(ctx, name)
	if err != nil || entry.Mode.Perm() != mode {
		t.Errorf("%s mode = %v, %v; want %v", name, entry.Mode, err, mode)
	}
}

func requireMissing(t *testing.T, filesystem *vfs.FS, name string) {
	t.Helper()
	if _, err := filesystem.Stat(context.Background(), name); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s stat = %v; want missing", name, err)
	}
}

// The patch grammar is
//
//	Hunk := "@@" [ header ] NEWLINE { HunkLine } [ "*** End of File" NEWLINE ]
//
// so a hunk may have no lines. Consecutive @@ headers narrow the context
// step by step, as when a class and then a method locate a change.
func TestAdversarialApplyPatchNestedHeaders(t *testing.T) {
	knownGap(t)
	filesystem := patchWorkspace(t, map[string]string{
		"code.py": "class A:\n    def f():\n        return 1\nclass B:\n    def f():\n        return 1\n",
	}, nil)
	status, stderr := runPatch(t, filesystem, "*** Begin Patch\n*** Update File: code.py\n@@ class B:\n@@     def f():\n-        return 1\n+        return 2\n*** End Patch\n")
	if status != 0 {
		t.Fatalf("status = %d, stderr %q", status, stderr)
	}
	requireFile(t, filesystem, "code.py", "class A:\n    def f():\n        return 1\nclass B:\n    def f():\n        return 2\n", 0o644)
}

func TestAdversarialApplyPatchFailuresWriteNothing(t *testing.T) {
	original := map[string]string{"a.txt": "one\ntwo\nthree\n", "b.txt": "alpha\nbeta\n", "dir/c.txt": "c\n"}
	for _, tc := range []struct{ name, patch string }{
		{"context mismatch in a later file", "*** Update File: a.txt\n@@\n-one\n+ONE\n*** Add File: new.txt\n+new\n*** Update File: b.txt\n@@\n-gamma\n+GAMMA\n"},
		{"context mismatch in a later hunk", "*** Update File: a.txt\n@@\n-one\n+ONE\n@@\n-four\n+FOUR\n"},
		{"hunks out of order", "*** Update File: a.txt\n@@\n-three\n+THREE\n@@\n-one\n+ONE\n"},
		{"add over an existing file", "*** Update File: a.txt\n@@\n-one\n+ONE\n*** Add File: b.txt\n+replaced\n"},
		{"add over a directory", "*** Add File: new.txt\n+new\n*** Add File: dir\n+replaced\n"},
		{"add beneath a file", "*** Add File: new.txt\n+new\n*** Add File: a.txt/child\n+child\n"},
		{"delete a missing file", "*** Delete File: a.txt\n*** Delete File: missing.txt\n"},
		{"delete a directory", "*** Delete File: a.txt\n*** Delete File: dir\n"},
		{"update a missing file", "*** Add File: new.txt\n+new\n*** Update File: missing.txt\n@@\n-x\n+y\n"},
		{"move onto an existing file", "*** Update File: a.txt\n*** Move to: b.txt\n@@\n-one\n+ONE\n"},
		{"unknown operation", "*** Delete File: a.txt\n*** Rename File: b.txt\n"},
		{"added line without plus", "*** Add File: new.txt\n+new\nmissing plus\n"},
		{"update without hunk", "*** Delete File: b.txt\n*** Update File: a.txt\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filesystem := patchWorkspace(t, original, nil)
			status, stderr := runPatch(t, filesystem, "*** Begin Patch\n"+tc.patch+"*** End Patch\n")
			if status == 0 || stderr == "" {
				t.Errorf("status = %d, stderr %q; want a failure with a diagnostic", status, stderr)
			}
			for name, data := range original {
				requireFile(t, filesystem, name, data, 0o644)
			}
			requireMissing(t, filesystem, "new.txt")
		})
	}
}

func TestAdversarialApplyPatchOperations(t *testing.T) {
	t.Run("move updates content and keeps the executable mode", func(t *testing.T) {
		filesystem := patchWorkspace(t, map[string]string{"bin/run": "#!/bin/sh\necho old\n"}, map[string]fs.FileMode{"bin/run": 0o755})
		status, stderr := runPatch(t, filesystem, "*** Begin Patch\n*** Update File: bin/run\n*** Move to: tools/new/run\n@@\n-echo old\n+echo new\n*** End Patch\n")
		if status != 0 {
			t.Fatalf("status = %d, stderr %q", status, stderr)
		}
		requireFile(t, filesystem, "tools/new/run", "#!/bin/sh\necho new\n", 0o755)
		requireMissing(t, filesystem, "bin/run")
	})
	t.Run("move without hunks renames", func(t *testing.T) {
		filesystem := patchWorkspace(t, map[string]string{"a.txt": "keep\nno newline"}, nil)
		status, stderr := runPatch(t, filesystem, "*** Begin Patch\n*** Update File: a.txt\n*** Move to: b.txt\n*** End Patch\n")
		if status != 0 {
			t.Fatalf("status = %d, stderr %q", status, stderr)
		}
		requireFile(t, filesystem, "b.txt", "keep\nno newline", 0o644)
		requireMissing(t, filesystem, "a.txt")
	})
	t.Run("update in place keeps the executable mode", func(t *testing.T) {
		filesystem := patchWorkspace(t, map[string]string{"run": "echo old\n"}, map[string]fs.FileMode{"run": 0o755})
		status, stderr := runPatch(t, filesystem, "*** Begin Patch\n*** Update File: run\n@@\n-echo old\n+echo new\n*** End Patch\n")
		if status != 0 {
			t.Fatalf("status = %d, stderr %q", status, stderr)
		}
		requireFile(t, filesystem, "run", "echo new\n", 0o755)
	})
	t.Run("add creates parents", func(t *testing.T) {
		filesystem := patchWorkspace(t, nil, nil)
		status, stderr := runPatch(t, filesystem, "*** Begin Patch\n*** Add File: a/b/c.txt\n+one\n+\n+three\n*** End Patch\n")
		if status != 0 {
			t.Fatalf("status = %d, stderr %q", status, stderr)
		}
		requireFile(t, filesystem, "a/b/c.txt", "one\n\nthree\n", 0o644)
	})
	t.Run("delete then add the same path", func(t *testing.T) {
		filesystem := patchWorkspace(t, map[string]string{"a.txt": "old\n"}, nil)
		status, stderr := runPatch(t, filesystem, "*** Begin Patch\n*** Delete File: a.txt\n*** Add File: a.txt\n+new\n*** End Patch\n")
		if status != 0 {
			t.Fatalf("status = %d, stderr %q", status, stderr)
		}
		requireFile(t, filesystem, "a.txt", "new\n", 0o644)
	})
	t.Run("two updates of one file apply in order", func(t *testing.T) {
		filesystem := patchWorkspace(t, map[string]string{"a.txt": "one\ntwo\n"}, nil)
		status, stderr := runPatch(t, filesystem, "*** Begin Patch\n*** Update File: a.txt\n@@\n-one\n+ONE\n*** Update File: a.txt\n@@\n-ONE\n+1\n*** End Patch\n")
		if status != 0 {
			t.Fatalf("status = %d, stderr %q", status, stderr)
		}
		requireFile(t, filesystem, "a.txt", "1\ntwo\n", 0o644)
	})
	t.Run("end of file anchors the last lines", func(t *testing.T) {
		filesystem := patchWorkspace(t, map[string]string{"a.txt": "x\ny\nx\n"}, nil)
		status, stderr := runPatch(t, filesystem, "*** Begin Patch\n*** Update File: a.txt\n@@\n x\n+z\n*** End of File\n*** End Patch\n")
		if status != 0 {
			t.Fatalf("status = %d, stderr %q", status, stderr)
		}
		requireFile(t, filesystem, "a.txt", "x\ny\nx\nz\n", 0o644)
	})
	t.Run("header anchor skips earlier matches", func(t *testing.T) {
		filesystem := patchWorkspace(t, map[string]string{"a.txt": "f:\n  v\ng:\n  v\n"}, nil)
		status, stderr := runPatch(t, filesystem, "*** Begin Patch\n*** Update File: a.txt\n@@ g:\n-  v\n+  w\n*** End Patch\n")
		if status != 0 {
			t.Fatalf("status = %d, stderr %q", status, stderr)
		}
		requireFile(t, filesystem, "a.txt", "f:\n  v\ng:\n  w\n", 0o644)
	})
}
