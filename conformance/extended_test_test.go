//go:build darwin || linux

package conformance

import "testing"

func TestBashExtendedCondition(t *testing.T) {
	for _, tc := range []struct{ name, script string }{
		{"glob operands and quoting", `pattern='*.txt'; [[ dir/a.txt == $pattern && dir/a.txt != "$pattern" && '*.txt' = "$pattern" ]]`},
		{"absence of word splitting and pathname expansion", `subject='one  two'; [[ $subject = 'one  two' && a.txt = *.txt && ! $subject = one*three ]]`},
		{"file tests and grouped conditions", `if [[ ! ( -d a.txt || -f missing ) && ( -d dir && -s a.txt ) ]]; then echo yes >out; fi; cat out`},
		{"string and integer comparisons", `number=13; [[ a < z && z > a && $number -gt 8 && 10 -le $number && 8 -ne $number ]]`},
		{"regular expression", `[[ 2.4.1 =~ ^[[:digit:]]+\.[[:digit:]]+\.[[:digit:]]+$ && aab =~ ^(a{1,2})b$ ]]`},
		{"dynamic regular expression and quoted fragments", `pattern='a[0-9]'; [[ a5 =~ $pattern && ! a5 =~ "$pattern" && 'x.yz' =~ ^'x.y'z$ ]]`},
		{"regular expression may span newline", `subject=$(printf 'first\nsecond'); [[ $subject =~ ^first.second$ ]]`},
		{"invalid regular expression has status two", `[[ word =~ [ ]]`},
		{"logical operators handle invalid regular expressions", `[[ ! word =~ [ ]] && [[ word =~ [ || yes ]] && echo fallback; [[ word =~ [ && yes ]]`},
		{"empty integer operands represent zero", `[[ '' -eq 0 && 1 -gt "$missing" ]]`},
		{"short circuit skips substitutions", `[[ word || -n $(echo unwanted >out) ]]; [[ '' && -n $(echo unwanted >also) ]]`},
		{"condition guards errexit", `set -e; [[ -z text ]] || echo fallback; if [[ -n '' ]]; then echo unreachable >out; fi`},
	} {
		t.Run(tc.name, func(t *testing.T) { runOracle(t, oracleCase{script: tc.script, exactStatus: true, bash: true}) })
	}
}
