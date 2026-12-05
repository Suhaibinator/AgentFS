//go:build darwin || linux

package conformance

import "testing"

func TestFindExpressions(t *testing.T) {
	for _, tc := range []struct{ name, script string }{
		{"precedence", "find . '(' -iname '*.TXT' -o -path './dir/sub/*' ')' ! -ipath './DIR/sub/deep*' -type f | sort"},
		{"not predicate", "find . -maxdepth 1 -not -iname '*.TXT' -type f | sort"},
		{"prune", "find . -path './dir' -prune -o -type f -print | sort"},
		{"empty", "mkdir extra-empty; : >zero; find extra-empty zero a.txt -empty"},
		{"size", "printf xx >two; : >zero; find a.txt two zero -type f -size 2c"},
		{"nul separators", "find a.txt b.txt -print0"},
		{"exec once per file", "find a.txt b.txt -exec cat '{}' ';'"},
		{"exec batch", "find a.txt b.txt -exec cat '{}' +"},
		{"delete postorder", "mkdir -p removed/sub; printf a > removed/sub/a; find removed -delete; test ! -e removed"},
	} {
		t.Run(tc.name, func(t *testing.T) { compareStatus(t, tc.script) })
	}
}

func TestFindNewer(t *testing.T) {
	const script = "printf ref >stamp-before; printf next >stamp-after; find stamp-before stamp-after -newer stamp-before"
	// Native filesystems can assign adjacent writes the same clock tick.
	const reference = "printf ref >stamp-before; /bin/sleep 0.05; printf next >stamp-after; find stamp-before stamp-after -newer stamp-before"
	runOracle(t, oracleCase{script: script, reference: reference, exactStatus: true})
}
