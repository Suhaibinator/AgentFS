package shell

import (
	"strconv"
	"strings"
	"testing"
)

// Each iteration builds the rule cache for 10,000 sibling directories.
// Keep path generation and pattern compilation out of the measurement.
func BenchmarkIgnoreRules(b *testing.B) {
	dirs := make([]string, 10_000)
	for i := range dirs {
		dirs[i] = "/repo/dir" + strconv.Itoa(i)
	}
	parent := parseIgnoreFile("/repo", strings.Repeat("*.log\n", 100), false, nil)
	for _, tc := range []struct {
		name     string
		parent   []ignoreRule
		ownEvery int
	}{
		{"NoRules", nil, 0},
		{"Inherited", parent, 0},
		{"OwnEvery100", parent, 100},
		{"OwnEveryDir", parent, 1},
	} {
		b.Run(tc.name, func(b *testing.B) {
			own := make([][]ignoreRule, len(dirs))
			if tc.ownEvery > 0 {
				for i := 0; i < len(dirs); i += tc.ownEvery {
					own[i] = parseIgnoreFile(dirs[i], "!keep.log", false, nil)
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				rules := make(ignoreRules, len(dirs)+1)
				rules["/repo"] = tc.parent
				for i, dir := range dirs {
					rules.extend(dir, own[i])
				}
			}
		})
	}
}
