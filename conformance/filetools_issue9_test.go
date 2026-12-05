//go:build darwin || linux

package conformance

import (
	"runtime"
	"strings"
	"testing"
)

func TestWCDirectoryOperands(t *testing.T) {
	const script = "wc -l dir a.txt; echo $?"
	runOracle(t, oracleCase{
		script: script, exactStatus: true,
		normalize: func(output string) string {
			var result strings.Builder
			for _, line := range strings.SplitAfter(output, "\n") {
				normalized := strings.Join(strings.Fields(line), " ")
				// BSD emits a diagnostic and status 1 but omits the
				// zero-count line that GNU prints for the directory.
				if runtime.GOOS == "darwin" && normalized == "0 dir" {
					continue
				}
				if normalized != "" {
					result.WriteString(normalized)
					result.WriteByte('\n')
				}
			}
			return result.String()
		},
	})
}
