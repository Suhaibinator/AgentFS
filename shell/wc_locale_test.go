package shell

import "testing"

func TestWCCharacterCountsWithInvalidUTF8(t *testing.T) {
	workspace := syntaxWorkspace(t)
	data := []byte("a\xffé\ufffd\n\xe2\x82")
	if err := workspace.WriteFile(t.Context(), "invalid.txt", data); err != nil {
		t.Fatal(err)
	}
	status, stdout, stderr := runScript(t, workspace, "LC_ALL=C.UTF-8 wc -lmc invalid.txt; LC_ALL=C wc -m invalid.txt")
	if status != 0 || stdout != " 1  4 10 invalid.txt\n10 invalid.txt\n" || stderr != "" {
		t.Fatalf("status = %d, stdout = %q, stderr = %q", status, stdout, stderr)
	}
}
