package shell

import (
	"io/fs"
	"testing"
)

func TestRedirectOwnerPermissions(t *testing.T) {
	for _, tc := range []struct {
		script string
		mode   fs.FileMode
	}{
		{"cat <file", 0244},
		{"echo changed >file", 0466},
		{"echo changed >>file", 0466},
	} {
		t.Run(tc.script, func(t *testing.T) {
			fsys := syntaxWorkspace(t)
			if err := fsys.WriteFileMode(t.Context(), "file", []byte("original"), tc.mode); err != nil {
				t.Fatal(err)
			}
			status, out, stderr := runScript(t, fsys, tc.script)
			if status != 1 || out != "" || stderr != "bash: line 1: file: Permission denied\n" {
				t.Errorf("status %d, stdout %q, stderr %q", status, out, stderr)
			}
			if data, err := fsys.ReadFile(t.Context(), "file"); err != nil || string(data) != "original" {
				t.Errorf("file contents %q, err %v", data, err)
			}
		})
	}
}

func TestRedirectInputEditRollback(t *testing.T) {
	for _, tc := range []struct {
		edit, input string
	}{
		{"mv a.txt missing dir", "a.txt"},
		{"mv a.txt missing dir", "dir/a.txt"},
		{"cp a.txt missing dir", "dir/a.txt"},
		{"rm a.txt missing", "a.txt"},
		{"sed -i 's/alpha/bye/' a.txt missing", "a.txt"},
	} {
		t.Run(tc.edit+"/"+tc.input, func(t *testing.T) {
			fsys := syntaxWorkspace(t)
			script := "{ " + tc.edit + " || echo changed >" + tc.input + "; cat; } <" + tc.input
			status, out, stderr := runScript(t, fsys, script)
			if status != 0 || out != "changed\n" || stderr == "" {
				t.Errorf("status %d, stdout %q, stderr %q", status, out, stderr)
			}
		})
	}
}

func TestRedirectInputMoveToScratch(t *testing.T) {
	fsys, _, _ := gitFixture(t)
	status, out, stderr := runScript(t, fsys, "{ mv file.txt /scratch; echo new >/scratch; cat; } <file.txt")
	if status != 0 || out != "base\n" || stderr != "" {
		t.Errorf("status %d, stdout %q, stderr %q", status, out, stderr)
	}
}
