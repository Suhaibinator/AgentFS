package shell

import (
	"strconv"
	"strings"
	"testing"
)

func TestCasePatternReuse(t *testing.T) {
	for _, tc := range []struct{ name, script, want string }{
		{"locale", `
			for LC_ALL in C.UTF-8 C C.UTF-8; do
				case é in [[:alpha:]]*) printf alpha;; *) printf other;; esac
				[[ é == [[:alpha:]]* ]]; echo ":$?"
			done`, "alpha:0\nother:1\nalpha:0\n"},
		{"byte subjects", `
			LC_ALL=C
			for x in é ab é a; do
				[[ $x == ?? ]]; echo "$?"
			done`, "0\n0\n0\n1\n"},
		{"expansion and quoting", `
			for p in 'a*' 'b*' 'a*'; do
				case abc in $p) echo "$p";; esac
				[[ abc != "$p" ]] || exit 1
			done`, "a*\na*\n"},
		{"command substitution", `
			for x in a ab abc; do
				[[ $x == $(echo "$x" >> log; printf 'a*') ]] || exit 1
			done
			cat log`, "a\nab\nabc\n"},
		{"nested bracket", `
			p='*[[=a=]]*[!b]'
			for x in ac ab abc ab; do
				case "$x" in $p) echo "$x";; esac
			done`, "ac\nabc\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, out, diag := runScript(t, syntaxWorkspace(t), tc.script)
			if status != 0 || out != tc.want || diag != "" {
				t.Fatalf("status %d, stdout %q, stderr %q, want stdout %q", status, out, diag, tc.want)
			}
		})
	}
}

func TestCasePatternCacheBounds(t *testing.T) {
	var b stepBudget
	// Repeated stars collapse to a tiny expression. Unicode classes grow.
	for _, pattern := range []string{strings.Repeat("*", maxCachedCasePatternBytes+1), strings.Repeat("[[:alpha:]]", 8)} {
		if b.casePattern(pattern, true) == nil || len(b.casePatterns) != 0 {
			t.Fatal("oversized pattern should compile without being retained")
		}
	}
	for i := range 3 * maxCachedCasePatterns {
		pattern := strconv.Itoa(i) + "*"
		first := b.casePattern(pattern, true)
		if first == nil || b.casePattern(pattern, true) != first {
			t.Fatalf("matcher for %q was not reused", pattern)
		}
		if len(b.casePatterns) > maxCachedCasePatterns {
			t.Fatalf("retained %d patterns", len(b.casePatterns))
		}
	}
}
