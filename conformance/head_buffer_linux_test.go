package conformance

import (
	"strings"
	"testing"
)

func TestLinuxCacheHeadBuffer(t *testing.T) {
	// A full first output block can be read back during the same head.
	// Check files with a newline in the next block and named operands
	// that share the output file but have their own read offset.
	for _, script := range []string{
		"head -n3 <short >>short",
		"head -n3 <exact >>exact",
		"head -n2 <long >>long",
		"head -n2 long >>long",
		"head -n2 - long <long >>long",
		"head -n2 long z >z",
		"head -n1 f z >z",
		"tail -n1 f z >z",
		"head -n2 wide z >z",
		"head -n2049 <many >>many",
		"echo end >>f; head -n -1 f z >z",
		"head -n -0 exact >>exact",
		"head -n -0 <long >>long",
		"{ head -n2; cat | wc -c; } <long >>long",
		"cp long a.txt; head -n2 dir/link >>a.txt",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, links: true, script: script, files: []extraFile{
				{name: "short", data: strings.Repeat("s", 4094) + "\n"},
				{name: "exact", data: strings.Repeat("e", 4095) + "\n"},
				{name: "long", data: strings.Repeat("l", 4999) + "\n"},
				{name: "wide", data: strings.Repeat("w", 9000) + "\n"},
				{name: "many", data: strings.Repeat("b\n", 2048)},
				// The second file's header crosses a block boundary.
				{name: "f", data: strings.Repeat("f", 4083) + "\n"},
			}})
		})
	}
}
