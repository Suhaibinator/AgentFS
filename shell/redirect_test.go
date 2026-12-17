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
