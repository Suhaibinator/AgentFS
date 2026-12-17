package conformance

import (
	"regexp"
	"testing"
)

// Ignore only the measured durations. Keep their unit, six fractional
// digits, labels, every byte count, diagnostics, status and resulting tree.
func TestLinuxCacheStatistics(t *testing.T) {
	duration := regexp.MustCompile("(?m)^[0-9]+[.][0-9]{6} seconds")
	for _, script := range []string{
		"rg --stats alpha a.txt", "rg --stats absent a.txt",
		"rg --stats -n -o a a.txt", "rg --stats -v alpha a.txt",
		"rg --stats -nC1 beta a.txt", "rg --stats -m1 -A1 alpha a.txt",
		"rg --stats -j1 alpha a.txt b.txt", "rg --stats --sort path -g '*.txt' alpha .",
		"rg --stats -j1 -l alpha a.txt b.txt", "rg --stats -j1 -c alpha a.txt b.txt",
		"rg --stats -j1 -q alpha a.txt b.txt", "rg --stats -c --include-zero absent a.txt",
		"rg --stats --files-without-match alpha b.txt", "rg --stats alpha missing",
		"rg --stats -U 'a\\nb' a.txt", "rg --stats alpha binary",
		"rg --stats -g binary alpha .", "rg --stats --no-stats alpha a.txt",
		"printf 'aa\\n' | rg --stats a",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "binary", data: "alpha\x00beta\nalpha2\n"},
			}, normalize: func(s string) string { return duration.ReplaceAllString(s, "TIME seconds") }})
		})
	}
}
