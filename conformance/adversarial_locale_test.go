//go:build darwin || linux

package conformance

import (
	"runtime"
	"testing"
)

// Guards: these agree under either model.
func TestAdversarialCLocaleGuards(t *testing.T) {
	files := []extraFile{{"u.txt", "é\nÉ\nab\nü x\n", 0o644}, {"ö.txt", "x\n", 0o644}}
	for _, script := range []string{
		`wc -c u.txt | sed 's/ //g'`,
		`sort u.txt`,
		`cat ö.txt`,
		`rg -c '^.$' u.txt`,
		`grep -w é u.txt; echo $?`,
		`head -n 1 u.txt | wc -c | sed 's/ //g'`,
	} {
		t.Run(script, func(t *testing.T) { compareFiles(t, script, files...) })
	}
}

// utf8Files exercise character semantics in a UTF-8 locale: accented,
// Greek, CJK and special case-folding letters (KELVIN SIGN, LONG S), a
// no-break space, and invalid UTF-8.
var utf8Files = []extraFile{
	{name: "u.txt", data: "é\nÉ\nab\nü x\néx\nxé\nnaïve café\nΣσς\nK\nK\nſ\n a b\n日本語\n"},
	{name: "ö.txt", data: "x\n"},
	{name: "bad.txt", data: "a\xffb\n\xc3\n"},
}

func compareUTF8(t *testing.T, script string) {
	t.Helper()
	runOracle(t, oracleCase{script: script, files: utf8Files, exactStatus: true, utf8: true})
}

// In a UTF-8 locale GNU and BSD grep, sed and find treat non-ASCII letters
// as members of [[:alpha:]] and friends, and as word characters for \w, \<,
// \>, \b and -w. "." never matches an invalid byte, and -i folds only
// simple case pairs, so "k" does not match KELVIN SIGN. AgentFS applies
// ASCII classes and word characters to UTF-8 text.
func TestAdversarialUTF8Locale(t *testing.T) {
	for _, script := range []string{
		`grep -c '[[:alpha:]]' u.txt`,
		`grep '^[[:alpha:]]*$' u.txt`,
		`grep '[[:upper:]]' u.txt`,
		`grep '[[:lower:]]' u.txt`,
		`grep '[[:alnum:]]x' u.txt`,
		`grep -c '\w' u.txt`,
		`grep '\W' u.txt`,
		`grep 'x\>' u.txt`,
		`grep '\<x' u.txt`,
		`grep '\bx' u.txt`,
		`grep -w 'x' u.txt`,
		`grep -w 'caf' u.txt; echo $?`,
		`grep -i 'k' u.txt`,
		`grep -c '^.$' bad.txt`,
		`grep 'a.b' bad.txt; echo $?`,
		`grep -a 'a.b' bad.txt; echo $?`,
		`sed 's/[[:alpha:]]/X/g' u.txt`,
		`find . -name '[[:alpha:]].txt' | grep -v '[a-z].txt'`,
	} {
		t.Run(script, func(t *testing.T) { knownGap(t); compareUTF8(t, script) })
	}
}

// GNU-only UTF-8 behavior: \w and \< in sed (BSD sed lacks them), a "."
// that skips an invalid byte in sed (BSD sed reports an error), and wc -m,
// which does not count invalid bytes (BSD counts them and warns).
func TestAdversarialGNUUTF8Locale(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("GNU sed and wc behavior")
	}
	for _, script := range []string{
		`sed 's/\w/X/g' u.txt`,
		`sed -E 's/\<./X/g' u.txt`,
		`sed 's/./X/' bad.txt`,
		`wc -m bad.txt`,
		`grep -c . bad.txt`,
	} {
		t.Run(script, func(t *testing.T) { knownGap(t); compareUTF8(t, script) })
	}
}

// UTF-8 guards that already agree with both platforms.
func TestAdversarialUTF8LocaleGuards(t *testing.T) {
	for _, script := range []string{
		`wc -m u.txt | sed 's/^ *//'`,
		`wc -c u.txt | sed 's/^ *//'`,
		`wc -l u.txt | sed 's/^ *//'`,
		`head -n 1 u.txt | wc -m | sed 's/^ *//'`,
		`sed 's/./X/g' u.txt`,
		`sed 's/[^a]/X/g' u.txt`,
		`sed -n '/^.\{2\}$/p' u.txt`,
		`sed -n '/^..$/p' u.txt`,
		`sed -E -n '/^.{3}$/p' u.txt`,
		`grep -c '^.$' u.txt`,
		`grep -c '^..$' u.txt`,
		`grep -x '.' u.txt`,
		`grep -x '..' u.txt`,
		`grep -x '...' u.txt`,
		`grep -i 'é' u.txt`,
		`grep -i 'É' u.txt`,
		`grep -i 'ü' u.txt`,
		`grep -i 'Ü X' u.txt`,
		`grep -i 'σ' u.txt`,
		`grep -i 'NAÏVE' u.txt`,
		`grep -w 'é' u.txt`,
		`grep -w 'café' u.txt`,
		`grep -E '^.{3}$' u.txt`,
		`grep '[é]' u.txt`,
		`grep -c '[^x]' u.txt`,
		`grep -F 'É' u.txt`,
		`find . -name '?.txt' | grep -v '[a-z].txt'`,
		`uniq u.txt`,
		`rg -c '^.$' u.txt`,
		`rg -i 'k' u.txt`,
		`rg -w x u.txt`,
	} {
		t.Run(script, func(t *testing.T) { compareUTF8(t, script) })
	}
}
