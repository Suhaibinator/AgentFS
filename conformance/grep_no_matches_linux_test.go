package conformance

import "testing"

// An empty pattern file and -m0 ordinarily skip the inputs. GNU grep -L
// still lists files without matches and reports unreadable operands.
func TestLinuxCacheGrepNoPossibleMatches(t *testing.T) {
	for _, script := range []string{
		"grep -L -f empty a.txt b.txt",
		"grep -LZ -f empty missing a.txt empty",
		"grep -L -f empty dir",
		"{ grep -L -f empty; cat; } <a.txt",
		"grep -Lq -f empty missing a.txt",
		"grep -c -f empty missing a.txt",
		"grep -Lv -f empty a.txt empty",
		"grep -v -f empty missing a.txt",
		"grep -L -f empty -e alpha a.txt b.txt",
		"grep -L -m0 alpha a.txt missing b.txt",
		"grep -Lv -m0 -f empty a.txt empty",
		"grep -m0 '[' a.txt",
		"grep -L -m0 '[' a.txt",
		"rg --files-without-match -v -f empty missing a.txt",
		"rg --files-without-match -m0 alpha a.txt",
		"rg --files -m0 a.txt",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}

// Inverting a list of empty patterns differs from inverting an empty
// pattern file. Check whether grep opens its inputs, even with no output.
func TestLinuxCacheGrepInvertedEmptyPatterns(t *testing.T) {
	for _, script := range []string{
		"grep -v '' a.txt >>a.txt",
		"grep -cv '' missing a.txt",
		"{ grep -v ''; cat; } <a.txt",
		"grep -v -e '\n' missing",
		"grep -Fv -e '' -e '' missing",
		"printf '\\n\\n' >blanks; grep -v -f blanks missing",
		"grep -Lv '' missing a.txt empty",
		"grep -vx '' a.txt >>a.txt",
		"grep -vw '' a.txt >>a.txt",
		"grep -v -e '' -e alpha a.txt >>a.txt",
		"grep -v ' ' a.txt >>a.txt",
		"grep -v '^' a.txt >>a.txt",
		"grep -v -f empty a.txt >>a.txt",
		"rg -v '' missing",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}
