package conformance

import "testing"

func TestLinuxCacheZeroLineCounts(t *testing.T) {
	for _, script := range []string{
		"tail -n -0 missing dir",
		"{ tail -n 0 - -; cat; } <a.txt",
		"{ head -n 1; tail --lines=0 missing dir -; cat; } <a.txt",
		"printf 'one\\ntwo\\n' | { tail -n0 - b.txt -; cat; }",
		"{ tail -0 -; cat; } <a.txt",
		"{ tail -n +0 - -; cat; } <b.txt",
		"tail -n +0 dir a.txt",
		"tail -n +1 missing dir b.txt 2>&1",
		"tail -n +2 dir a.txt",
		"head -n 0 dir",
		"head -n 0 dir missing a.txt 2>&1",
		"{ head --lines=+0 missing dir - -; cat; } <a.txt",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
	for _, script := range []string{"head -n0 a.txt b.txt", "tail -n0 a.txt b.txt"} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, denied: "a.txt"})
		})
	}
}
