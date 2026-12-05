package shell

import "testing"

func TestMovePreservesVirtualModificationTimes(t *testing.T) {
	workspace := syntaxWorkspace(t)
	status, stdout, stderr := runScript(t, workspace, "mkdir folder; echo old >folder/source; echo stamp >stamp; mv folder renamed; cp renamed/source copied")
	if status != 0 || stdout != "" || stderr != "" {
		t.Fatalf("status %d, stdout %q, stderr %q", status, stdout, stderr)
	}
	directory, err := workspace.ModTime(t.Context(), "renamed")
	if err != nil {
		t.Fatal(err)
	}
	moved, err := workspace.ModTime(t.Context(), "renamed/source")
	if err != nil {
		t.Fatal(err)
	}
	stamp, err := workspace.ModTime(t.Context(), "stamp")
	if err != nil {
		t.Fatal(err)
	}
	copied, err := workspace.ModTime(t.Context(), "copied")
	if err != nil {
		t.Fatal(err)
	}
	if !directory.Before(stamp) || !moved.Before(stamp) || !copied.After(stamp) {
		t.Fatalf("unexpected ordering: directory %v, moved %v, stamp %v, copied %v", directory, moved, stamp, copied)
	}
}
