//go:build darwin || linux

package conformance

import (
	"runtime"
	"testing"
)

func TestCutConformance(t *testing.T) {
	for _, script := range []string{
		"cut -c1-2,4 a.txt dir/a.txt",
		"printf 'a:b:c\\na::c\\nplain\\n' | cut -s -d: -f2-",
		"printf 'one\\ttwo\\nplain\\n' | cut -f2",
		"grep -n alpha a.txt | cut -d: -f1",
	} {
		t.Run(script, func(t *testing.T) { compareStatus(t, script) })
	}
	if runtime.GOOS != "linux" {
		return
	}
	for _, script := range []string{
		"cut b.txt --characters=-1,3- --output-delimiter=:",
		"printf 'one:two:\\nthree\\nfour::six' | cut --only-delimited -d: --fields=2 --complement --output-delimiter=' / '",
		"printf 'a:b\\000c:d' | cut -zsd: -f2",
		"printf 'a\\nb\\nc\\n' | cut -d '\n' -f2-",
		"printf 'abc\\n' | cut -b 1 - a.txt -",
		"cp a.txt ./-n; cut -c1 -- -n",
		"cut -c1 missing dir dir/link dir/dangling b.txt",
		"cut -c1 '' /dev/null dir a.txt",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{script: script, linuxMatrix: true, links: true})
		})
	}
}
