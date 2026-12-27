package conformance

import "testing"

func TestLinuxCacheGrepBinaryContext(t *testing.T) {
	for _, args := range []string{
		"-A1 foo binary a", "-B1 foo binary binary a", "-C0 foo a binary a",
		"-A1 foo a binary", "-A1 -I foo binary a", "-A1 other binary a",
		"-C1 -v foo binary a", "-A1 --no-group-separator foo binary a",
		"-A1 --group-separator=X foo binary a", "-A1 -o foo binary a",
	} {
		t.Run(args, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: "grep " + args + " >out 2>&1", files: []extraFile{
				{name: "binary", data: "foo\x00bar\n"},
				{name: "a", data: "other\nfoo\nlast\n"},
			}})
		})
	}
}

func TestLinuxCacheGrepOnlyMatchingContext(t *testing.T) {
	for _, script := range []string{
		"grep -o foo a a", "grep -o -A1 foo a a", "grep -o -C1 foo a a",
		"grep -o -B1 foo a", "grep -o -A0 '^' a a", "grep -vo -C1 foo a",
		"grep -o -A4 -m1 foo a", "grep -vo -m1 -A1 -f empty a",
		"grep -von -C1 -e foo -e bar a", "rg --sort path -o -A1 foo a a",
		"rg --sort path -vo -C1 foo a",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "a", data: "other\nfoo bar foo\ngap\ngap\nfoo\nlast\n"},
			}})
		})
	}
}
