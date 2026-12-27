package conformance

import (
	"strings"
	"testing"
)

func TestLinuxCacheNestedBrackets(t *testing.T) {
	for _, locale := range []string{"C", "C.UTF-8"} {
		for _, script := range []string{
			// An early match leaves the second bracket in the suffix.
			// A failed equivalence test reads its contents as more members.
			`case Z in [X[=a=]]Z[ac]) echo matched;; esac`,
			// A literal bracket can give three endings, depending on
			// whether X, the equivalence member, or a later member wins.
			`for p in '[X[=[=]]a]' '[X[=]=]]a]' '[X[=[=]]a[xy]' '[X[=]=]]a[xy]'; do for x in X a '[' ']' 'Xa]' '[a]' ']a]' 'Xax' '[ax' 'X]a]' 'X=]]a]'; do case "$x" in $p) printf '<%s:%s>' "$p" "$x";; esac; done; done`,
			// The leading star can retry the bracket until it reaches
			// the next star. It cannot retry after the suffix fails.
			`case ab in *[[=a=]]*[!b]) echo yes;; *) echo no;; esac`,
			`case 'X]' in *[X[=[=]]*a]) echo yes;; *) echo no;; esac`,
			// Each ambiguous bracket can reach a different star, including
			// one that only appears along the first path through a bracket.
			`for p in '*[[=a=]][b]*[[=a=]]*[!b]' '[[=a=]]*[b][[=a=]]*[!b]' '[[=a=]]*[!b][[=a=]]*[!b]'; do for x in bab bba aaab ababb ababa; do case "$x" in $p) printf '<%s:%s>' "$p" "$x";; esac; done; done`,
			`for p in '*[[=a=]]Z[!b]' '*[[=a=]]Z*[!b]' '*[[=a=]]?[!b]*Z' '*x[[=a=]]*[b-d]'; do for x in b ab aZb aZc abZ xab xaZb xaZc; do case "$x" in $p) printf '<%s:%s>' "$p" "$x";; esac; done; done`,
			`mkdir d; cd d; touch b ab ac aZb aZc abZ xab xaZb xaZc; printf '<%s>' *[[=a=]]*[!b] *[[=a=]]Z[!b] *[[=a=]]Z*[!b]`,
			`for p in '[X[=a=]]Z[ac]' '[X[=a=]]Z[b-d]' '[X[=a=]]Z[!ac]' '[X[=a=]]Z*[ac]'; do for x in X a c Z '[' ']' XZa aZc aZb ZZa XZbc; do case "$x" in $p) printf '<%s:%s>' "$p" "$x";; esac; done; done`,
			// The dash makes the closing bracket a range endpoint.
			`for x in X-a a-c ']' '[' -; do case "$x" in [X[=a=]]-[ac]) echo "$x";; esac; done`,
			`for p in '[X[=[=]]-Z]' '[X[=]=]]-Z]'; do for x in Z - '[' ']' 'X]-Z]'; do case "$x" in $p) printf '<%s:%s>' "$p" "$x";; esac; done; done`,
			// The range consumes the first '[' literally. A match on '='
			// then encounters an invalid [= while skipping the rest.
			`set -o pipefail; mkdir d; cd d; touch X x 'X]' '[]' '=]'; find . -name '[Xb-[=[=]]' | sort`,
			`set -o pipefail; mkdir d; cd d; touch X x 'Xz]' '[z]' '=z]'; find . -iname '[Xb-[=[=]z]' | sort`,
			// A skipped equivalence class can itself contain a ']'.
			`set -o pipefail; mkdir d; cd d; touch X x 'X]' '=]' '==]]'; find . -name '[Xb-[=]=]]' | sort`,
			`set -o pipefail; mkdir d; cd d; touch X x 'Xz]' 'xz]' '==]z]'; find . -iname '[Xb-[=]=]z]' | sort`,
			`set -o pipefail; mkdir d; cd d; touch 'X]' 'X=]]' 'Xa]' 'X=]a]'; find . -name '[Xa-[=]=][]]' | sort; find . -name '[Xa-[=]=]\a]*' | sort`,
		} {
			t.Run(locale+"/"+script, func(t *testing.T) {
				runOracle(t, oracleCase{linuxMatrix: true, prime: true, utf8: locale != "C", script: script})
			})
		}
	}
}

// A valid pattern can reach Go's regexp nesting limit after adding
// the alternatives that enforce Bash's wildcard matching order.
func TestLinuxCacheNestedBracketDepth(t *testing.T) {
	const n = 512
	pattern := strings.Repeat("*[[=a=]][a]", n) + "*"
	script := "p='" + pattern + "'; for x in " + strings.Repeat("aa", n) + " " + strings.Repeat("bb", n) +
		`; do case "$x" in $p) echo yes;; *) echo no;; esac; done`
	runOracle(t, oracleCase{linuxMatrix: true, script: script})
}
