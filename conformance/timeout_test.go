//go:build darwin || linux

package conformance

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestTimeoutConformance(t *testing.T) {
	if _, err := os.Stat(filepath.Join(unixTools, "timeout")); os.IsNotExist(err) {
		t.Skip("native timeout is unavailable")
	}
	for _, script := range []string{
		`timeout -- .5s printf '<%s>\n' 'two words' '' '-v'`,
		`timeout 0 grep missing a.txt`,
		`timeout .5m cat <a.txt | head -n 1`,
		`timeout 1h timeout 1d cat a.txt >out; cat out`,
		`printf() { echo shadowed; }; timeout 2 printf '%s\n' utility`,
		`f() { echo wrong; }; timeout 2 f`,
		`timeout 2 exit`,
		`timeout 2 ./a.txt`,
		`timeout 2 ./missing`,
		// The oracle reserves status 125 for its own setup failures.
		`timeout bad cat; echo $?`,
		`timeout .02 seq 1 1000000000 >/dev/null`,
		`timeout 1e1 printf ok; echo $?`,
		`timeout ' 0x1p-2' printf ok; echo $?`,
		`timeout 1e printf ok; echo $?`,
	} {
		t.Run(script, func(t *testing.T) { compareStatus(t, script) })
	}
	if runtime.GOOS == "linux" {
		// BSD uses a different status for a missing operand.
		for _, script := range []string{
			`timeout 1; echo $?`,
			// BSD rejects infinity and -0, and accepts NaN.
			`timeout inf printf ok; echo $?`,
			`timeout -- -0 printf ok; echo $?`,
			`timeout -0 printf ok; echo $?`,
			`timeout nan printf ok; echo $?`,
		} {
			t.Run(script, func(t *testing.T) { compareStatus(t, script) })
		}
	}
}
