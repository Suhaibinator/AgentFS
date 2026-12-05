//go:build darwin || linux

package conformance

import (
	"runtime"
	"testing"
)

func TestGrepOnlyMatching(t *testing.T) {
	files := []extraFile{
		{name: "matches.txt", data: "alpha,alpha! ALPHA\nbeta alphabet alpha\nnone\n"},
		{name: "more.txt", data: "alpha! alpha\n"},
		{name: "xs.txt", data: "no\nxxx x\n"},
		{name: "binary.txt", data: "alpha\x00alpha alpha\n"},
	}
	for _, tc := range []struct {
		name, script string
	}{
		{"literal", "grep -o alpha matches.txt"},
		{"bundled no file prefixes", "grep -ohnE 'al|alpha' matches.txt more.txt"},
		{"file and line prefixes", "grep -onH alpha matches.txt"},
		{"whole word and ignore case", "grep -oniw alpha matches.txt"},
		{"fixed multiple patterns", "grep -oF -e al -e alpha matches.txt"},
		{"empty matches", "grep -o 'x*' xs.txt; echo $?"},
		{"zero width selects line", "grep -o '^' xs.txt; echo $?"},
		{"count selected lines", "grep -oc alpha matches.txt"},
		{"list selected files", "grep -ol alpha matches.txt more.txt"},
		{"quiet", "grep -oq alpha matches.txt"},
		{"recursive prefixes", "grep -onr alpha dir"},
		{"binary treated as text", "grep -ao alpha binary.txt"},
		{"no matches", "grep --only-matching x empty"},
	} {
		t.Run(tc.name, func(t *testing.T) { compareFiles(t, tc.script, files...) })
	}
	if runtime.GOOS == "linux" {
		t.Run("binary invert preserves the diagnostic", func(t *testing.T) {
			compareFiles(t, "grep -ov alpha mixed.bin", extraFile{name: "mixed.bin", data: "alpha\x00other\n"})
		})
	}
	t.Run("invert is silent but selects lines", func(t *testing.T) {
		script := "grep -ov alpha matches.txt; echo $?"
		reference := script
		if runtime.GOOS == "darwin" {
			// BSD prints selected nonmatching lines. Check GNU-style
			// output and the native selection status separately.
			reference = "grep -v alpha matches.txt >/dev/null; echo $?"
		}
		runOracle(t, oracleCase{script: script, reference: reference, files: files, exactStatus: true})
	})
}
