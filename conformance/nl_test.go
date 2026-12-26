//go:build darwin || linux

package conformance

import (
	"runtime"
	"testing"
)

func TestNLConformance(t *testing.T) {
	for _, script := range []string{
		"nl a.txt",
		"printf 'a\\n\\nb\\n' | nl -ba -v3 -i2 -nrz -w4 -s ': '",
		"nl -ba dir/a.txt | sed -n '2p'",
	} {
		t.Run(script, func(t *testing.T) { compareStatus(t, script) })
	}
	if runtime.GOOS != "linux" {
		return
	}
	for _, script := range []string{
		"nl b.txt --body-numbering=a --number-separator=. --number-format=ln --number-width=2 a.txt",
		"printf 'a\\n\\n\\nb\\n\\n' | nl -ba -l2 -nrz -v-3 -i2",
		"printf 'a\\n::\\nb\\n::::\\nc\\n::::::\\nd' | nl -d:: -fa -ha -p",
		"printf '::\\n\\nabc\\n' | nl -ba -d '' -d:: -l-0",
		"nl -bp'^alpha$' a.txt dir/link",
		"printf 'first\\n' | nl missing - dir dir/dangling b.txt",
		"nl -v9223372036854775807 a.txt",
		"nl -ba '' /dev/null dir a.txt",
		"cp b.txt ./-t; nl -- -t",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{script: script, linuxMatrix: true, links: true})
		})
	}
}
