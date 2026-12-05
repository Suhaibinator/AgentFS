package shell

import (
	"strings"
	"testing"
)

func TestUnixOperandForms(t *testing.T) {
	for _, tt := range []struct {
		name, script, stdout string
		status               int
		stderr               string
	}{
		{"tail obsolete offset", "echo -e '1\\n2\\n3' > n; tail +2 n; tail +3 < n; tail +1l n", "2\n3\n3\n1\n2\n3\n", 0, ""},
		{"tail obsolete offset needs one operand", "tail +2 a.txt a.txt", "==> a.txt <==\nalpha\n\n==> a.txt <==\nalpha\n", 1, "+2"},
		{"tail obsolete byte offset is unsupported", "tail +2c a.txt", "", 1, "unsupported obsolete option"},
		{"cp reads a device as a file", "cp /dev/null new; cp /dev/null a.txt; wc -c new a.txt; ls -l new", "0 new\n0 a.txt\n0 total\n-rw-r--r-- new\n", 0, ""},
		{"cp writes into a device", "cp a.txt /dev/null; cat /dev/null; cp a.txt /dev/; echo $?", "1\n", 0, "read-only"},
		{"cp -r of a device is unsupported", "cp -r /dev/null copy", "", 1, "unsupported file type"},
		{"find keeps operand spelling", "find dir// -name a.txt; find ./dir/ -name a.txt", "dir//a.txt\n./dir/a.txt\n", 0, ""},
		{"rg keeps operand spelling", "rg -l inner dir//", "dir//a.txt\n", 0, ""},
		{"grep trims operand slashes", "grep -r inner dir//", "dir/a.txt:inner\n", 0, ""},
		{"grep -r without operand", "cd dir; grep -r inner; grep -rl inner", "a.txt:inner\na.txt\n", 0, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			status, out, diagnostic := runScript(t, syntaxWorkspace(t), tt.script)
			if status != tt.status || out != tt.stdout || !strings.Contains(diagnostic, tt.stderr) || tt.stderr == "" && diagnostic != "" {
				t.Fatalf("Run(%q) = status %d, stdout %q, stderr %q; want status %d, stdout %q, stderr containing %q", tt.script, status, out, diagnostic, tt.status, tt.stdout, tt.stderr)
			}
		})
	}
}

func TestApplyPatchStackedHeaders(t *testing.T) {
	code := "class A:\n    def f():\n        return 1\n    def g():\n        return 1\nclass B:\n    def f():\n        return 1\n    def g():\n        return 1\n"
	t.Run("narrow step by step", func(t *testing.T) {
		filesystem := patchWorkspace(t, map[string]string{"code.py": code}, nil)
		status, stderr := runPatch(t, filesystem, "*** Begin Patch\n*** Update File: code.py\n@@ class B:\n@@     def g():\n-        return 1\n+        return 2\n@@ class A:\n*** End Patch\n")
		if status == 0 {
			t.Fatalf("a trailing header without lines was accepted")
		}
		status, stderr = runPatch(t, filesystem, "*** Begin Patch\n*** Update File: code.py\n@@ class A:\n@@     def g():\n-        return 1\n+        return 3\n@@ class B:\n@@     def g():\n-        return 1\n+        return 2\n*** End Patch\n")
		if status != 0 {
			t.Fatalf("status = %d, stderr %q", status, stderr)
		}
		requireFile(t, filesystem, "code.py", "class A:\n    def f():\n        return 1\n    def g():\n        return 3\nclass B:\n    def f():\n        return 1\n    def g():\n        return 2\n", 0o644)
	})
	t.Run("missing anchor", func(t *testing.T) {
		filesystem := patchWorkspace(t, map[string]string{"code.py": code}, nil)
		status, stderr := runPatch(t, filesystem, "*** Begin Patch\n*** Update File: code.py\n@@ class C:\n@@     def g():\n-        return 1\n+        return 2\n*** End Patch\n")
		if status == 0 || !strings.Contains(stderr, "class C:") {
			t.Fatalf("status = %d, stderr %q", status, stderr)
		}
		requireFile(t, filesystem, "code.py", code, 0o644)
	})
}
