package conformance

import "testing"

func TestLinuxCacheGrepInputOffset(t *testing.T) {
	for _, script := range []string{
		"{ grep -m1 alpha; cat; } <a.txt",
		"{ grep -m1 -A1 alpha; cat; } <a.txt",
		"{ grep -m1 -nb alpha - -; cat; } <a.txt",
		"{ grep -m1 alpha - b.txt -; cat; } <a.txt",
		"{ grep -m1 beta - a.txt -; cat; } <a.txt",
		"{ head -n1; grep -m1 -c beta; cat; } <a.txt",
		"{ grep -m1 -v alpha; cat; } <a.txt",
		"{ grep -m1 -o a; cat; } <a.txt",
		"{ grep -m1 gamma; cat; } <b.txt",
		"{ grep -m2 beta; cat; } <a.txt",
		"{ grep -m1 -q alpha; cat; } <a.txt",
		"{ grep -m1 -l alpha; cat; } <a.txt",
		"{ grep -m1 alpha; echo extra >>a.txt; cat; } <a.txt",
		"cat a.txt | { grep -m1 alpha; cat; }",
		"{ grep -m1 alpha; cat; } <<EOF\nalpha\nbeta\nEOF\n",
		"{ grep -m1 alpha; cat; } <binary",
		"{ grep -m1 -c beta; cat; } <binary",
		"{ grep -m1 -a alpha; cat; } <binary",
		"{ grep -m1 -z alpha; cat; } <binary",
		"{ rg -m1 alpha; cat; } <a.txt",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "binary", data: "alpha\x00beta\nalpha\n"},
			}})
		})
	}
}
