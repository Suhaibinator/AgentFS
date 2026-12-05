//go:build darwin || linux

package conformance

import (
	"runtime"
	"testing"
)

func TestSeqIntegerConformance(t *testing.T) {
	for _, script := range []string{
		"seq 3",
		"seq -3 2",
		"seq 5 -2 -1",
		"seq -- -3 2 4",
		"seq -w 8 2 13",
		"seq -w -3 1 1",
		"seq 2 0 4",
		"for i in $(seq 1 3); do printf '[%s]\n' \"$i\"; done",
	} {
		t.Run(script, func(t *testing.T) { compareStatus(t, script) })
	}

	// GNU separates the values and always terminates the result with a newline.
	// BSD emits its separator after the last value too. Remove that trailing
	// separator in the BSD reference and supply the newline.
	reference := "seq -ws, 8 2 13"
	if runtime.GOOS == "darwin" {
		reference = `values=$(seq -ws, 8 2 13); printf '%s\n' "${values%,}"`
	}
	runOracle(t, oracleCase{
		script:      "seq -ws, 8 2 13",
		reference:   reference,
		exactStatus: true,
	})

	if runtime.GOOS == "linux" {
		for _, script := range []string{
			"seq 0",
			"seq 3 1",
			"seq 1 -1 3",
			"seq -w 001 003",
			"seq -s '' 3",
		} {
			t.Run(script, func(t *testing.T) { compareStatus(t, script) })
		}
	}
}
