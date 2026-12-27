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
