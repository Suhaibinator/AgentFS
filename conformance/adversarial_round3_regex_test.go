//go:build darwin || linux

package conformance

import (
	"runtime"
	"testing"
)

var regexRound3Files = []extraFile{
	{name: "r.txt", data: "ab\nabc\nabcd\nxyz\na b\n*a\n{1}\na{1\nfoo_bar baz\nx.y\n(a)\na|b\n^a\na$\n\n tab\there\nAbC\n"},
	{name: "s.txt", data: "xyz\nabcd\nfoo bar\na.b.c\n\nbaaac\nend\n"},
}

// POSIX regular expressions that GNU and BSD grep and sed treat the same way
// and AgentFS does not: an invalid interval or range is an error, and grep
// reads an unmatched ")" in an extended expression as an ordinary character.
// (GNU sed rejects that ")", as AgentFS does.)
func TestAdversarialRegexRound3(t *testing.T) {
	for _, script := range []string{
		`grep -E 'a{1,2,3}' r.txt; echo $?`,
		`sed -E 's/a{1,2,3}/X/' s.txt; echo $?`,
		`grep '[[:alpha:]-z]' r.txt; echo $?`,
		`sed 's/[[:alpha:]-z]/X/' s.txt; echo $?`,
		`grep -E ')' r.txt; echo $?`,
		`grep -E 'a)' r.txt; echo $?`,
	} {
		t.Run(script, func(t *testing.T) { knownGap(t); compareFiles(t, script, regexRound3Files...) })
	}
}

// GNU sed's \xHH escape names a byte, in the regex and in the replacement.
// BSD sed agrees. AgentFS converts each byte value to a Unicode code point,
// so a UTF-8 sequence spelled byte by byte neither matches nor is produced.
func TestAdversarialSedByteEscapes(t *testing.T) {
	for _, script := range []string{
		`echo café | sed 's/\xc3\xa9/e/'`,
		`echo abc | sed 's/b/\xc3\xa9/'`,
	} {
		t.Run(script, func(t *testing.T) { knownGap(t); compareStatus(t, script) })
	}
}

// GNU-only regex behavior. AgentFS follows current GNU where the BSD tools
// differ: GNU grep rejects a character class written without its outer
// brackets, which BSD reads as a bracket expression, and reads a leading "*"
// in an extended expression as a literal, which BSD rejects.
func TestAdversarialGNURegexRound3(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("GNU grep behavior; BSD grep accepts [:alpha:] as a bracket expression and rejects a leading *")
	}
	for _, script := range []string{
		`grep '[:alpha:]' r.txt; echo $?`,
		`grep -E '*a' r.txt; echo $?`,
		`grep -E 'a|*b' r.txt; echo $?`,
	} {
		t.Run(script, func(t *testing.T) { knownGap(t); compareFiles(t, script, regexRound3Files...) })
	}
}

// Guards for the POSIX translator and its word-assertion VM that agree with
// GNU and BSD grep and sed.
func TestAdversarialRegexGuardsRound3(t *testing.T) {
	for _, script := range []string{
		`grep '*a' r.txt; echo $?`,
		`grep '\(*a\)' r.txt; echo $?`,
		`grep 'a\|*b' r.txt; echo $?`,
		`grep -E '(^a|c$)' r.txt; echo $?`,
		`grep -E 'x(^a)' r.txt; echo $?`,
		`grep '\(^a\)' r.txt; echo $?`,
		`grep 'x\(^a\)' r.txt; echo $?`,
		`grep 'b\(c$\)' r.txt; echo $?`,
		`grep '^a\|^x' r.txt; echo $?`,
		`grep 'a^' r.txt; echo $?`,
		`grep '\^a' r.txt; echo $?`,
		`grep 'a\$' r.txt; echo $?`,
		`grep -E '(a|ab)(c|bcd)' r.txt; echo $?`,
		`grep -E '((a)|b)+c' r.txt; echo $?`,
		`grep -E '(a(b(c)))d' r.txt; echo $?`,
		`grep -E '(ab){2}' r.txt; echo $?`,
		`grep -E 'a{0}b' r.txt; echo $?`,
		`grep -E 'a??' r.txt | head -n 2`,
		`grep -E '\<(a|x)' r.txt; echo $?`,
		`grep -E '(\<a|z\>)' r.txt; echo $?`,
		`grep '\(\<b\)' r.txt; echo $?`,
		`grep -E '\<b' r.txt; echo $?`,
		`grep -E 'b\>|^x' r.txt; echo $?`,
		`grep -E '\<\>' r.txt; echo $?`,
		`grep -E '\>a' r.txt; echo $?`,
		`grep -E 'a\<' r.txt; echo $?`,
		`grep -c -E '\<' r.txt`,
		`grep -c -E '\>' r.txt`,
		`grep -E '\bba' r.txt; echo $?`,
		`grep -E 'o\B_' r.txt; echo $?`,
		`grep -w 'ab' r.txt; echo $?`,
		`grep -w -E 'a|ab' r.txt; echo $?`,
		`grep -w -E 'ab|a' r.txt; echo $?`,
		`grep -x -E 'ab|abc' r.txt; echo $?`,
		`grep -x 'ab\|abc' r.txt; echo $?`,
		`grep -w 'foo' r.txt; echo $?`,
		`grep -w 'bar' r.txt; echo $?`,
		`grep -w 'foo_bar' r.txt; echo $?`,
		`grep -x '' r.txt | wc -l | sed 's/ //g'`,
		`grep -e a -e '' r.txt | wc -l | sed 's/ //g'`,
		`grep '[]a]' r.txt | head -n 2`,
		`grep '[^]a]' r.txt | head -n 2`,
		`grep '[a-]' r.txt | head -n 2`,
		`grep -c '[]-a]' r.txt`,
		`grep '[[.a.]]b' r.txt | head -n 1`,
		`grep '[[=a=]]b' r.txt | head -n 1`,
		`grep '[z-a]' r.txt; echo $?`,
		`grep '[[:foo:]]' r.txt; echo $?`,
		`grep '[[:alpha:]' r.txt; echo $?`,
		`grep '[a' r.txt; echo $?`,
		`grep -E '[a' r.txt; echo $?`,
		`grep 'a\]' r.txt; echo $?`,
		`grep 'a]' r.txt; echo $?`,
		`grep -E 'a]' r.txt; echo $?`,
		`grep -E 'a}' r.txt; echo $?`,
		`grep -E '(' r.txt; echo $?`,
		`grep '\)' r.txt; echo $?`,
		`grep '\(' r.txt; echo $?`,
		`grep '(a)' r.txt; echo $?`,
		`grep 'a|b' r.txt; echo $?`,
		`grep -E 'a\|b' r.txt; echo $?`,
		`grep -i 'abc' r.txt`,
		`grep -i '[a-c]B' r.txt`,
		`grep -i -E '[[:upper:]]b[[:lower:]]' r.txt`,
		`grep -E 'a{2,1}' r.txt; echo $?`,
		`grep 'a\{2,1\}' r.txt; echo $?`,
		`grep -E '\w+\s' r.txt; echo $?`,
		`grep '\W' r.txt | head -n 2`,
		`grep '\S\s\S' r.txt`,
		`sed -E 's/(a*)(ab)?b?/[\1][\2]/' s.txt`,
		`sed -E 's/(a|b)*/<&>/' s.txt`,
		`sed 's/a*/-/g' s.txt`,
		`sed 's/b*/-/g' s.txt`,
		`sed -n '/a/,/c/p' s.txt`,
		`sed -n '/b/,/b/p' s.txt`,
		`sed -n '2,1p' s.txt`,
		`sed -n '/xyz/,3p' s.txt`,
		`sed -n '/end/,2p' s.txt`,
		`sed -n '/a/p; s//X/p' s.txt`,
		`echo 'a|b' | sed 's|a\|b|X|'`,
		`echo 'a.b' | sed 's.a\.b.X.'`,
		`echo 'axb' | sed 's.a\.b.X.'`,
		`echo abab | sed -E 's/(ab)*/X/g'`,
		`echo abc | sed -E 's/(b)|(c)/[\1\2]/g'`,
		`echo abc | sed -E 's/(x)?b/[\1]/'`,
		`echo abc | sed -n 's/b/B/gp'`,
		`echo abc | sed -n 's/b/B/pg'`,
		`echo abc | sed -e 's/b/B/;' -e '' -e p`,
		`echo abc | sed ';;'`,
		`sed -n '$p' b.txt empty`,
		`sed -n '$p' empty b.txt`,
		`echo abc | sed 's/a/\1/'; echo $?`,
		`echo abc | sed -E 's/(a)/\2/'; echo $?`,
	} {
		t.Run(script, func(t *testing.T) { compareFiles(t, script, regexRound3Files...) })
	}
}

// Guards where AgentFS follows GNU grep and sed and BSD differs: the sed
// subexpression match rule, word assertions, \b and \B, case conversion,
// \+, an unterminated last line, empty alternatives, and {,n} intervals.
func TestAdversarialGNURegexGuardsRound3(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("GNU grep and sed behavior")
	}
	for _, script := range []string{
		`grep -c '\b' r.txt`,
		`sed -E 's/(x|xy)(z|yz)/[\1][\2]/' s.txt`,
		`sed -E 's/(a|ab)(c|bcd)(d*)/[\1][\2][\3]/' s.txt`,
		`sed -E 's/(b|ba)(a*)/[\1][\2]/' s.txt`,
		`sed -E 's/\<./X/g' s.txt`,
		`sed -E 's/\>/|/g' s.txt`,
		`sed 's/\b/|/g' s.txt`,
		`sed 's/\B/-/g' s.txt`,
		`sed -E 's/(\<a|c\>)/[&]/g' s.txt`,
		`sed -E 's/x*\>/!/g' s.txt`,
		`echo abc | sed 's/\(b\)/\U\1x\E\1/'`,
		`echo 'hello world' | sed 's/\w\+/\u&/g'`,
		`echo 'hello world' | sed -E 's/(\w)(\w*)/\U\1\L\2/g'`,
		`echo 'a  b' | sed 's/ \+/_/g'`,
		`cat b.txt | sed p`,
		`sed -n '2p;2p' b.txt`,
		`grep -c '\B' r.txt`,
		`grep -w '' r.txt | wc -l | sed 's/ //g'`,
		`grep 'b$\|z$' r.txt; echo $?`,
		`grep -E '(\<)?b' r.txt | head -n 3`,
		`grep -E 'a|' r.txt | wc -l | sed 's/ //g'`,
		`grep -E 'a{,1}b' r.txt; echo $?`,
		`grep 'a**' r.txt | head -n 2`,
	} {
		t.Run(script, func(t *testing.T) { compareFiles(t, script, regexRound3Files...) })
	}
}
