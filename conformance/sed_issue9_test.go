//go:build darwin || linux

package conformance

import "testing"

func TestSedNumericByteEscapes(t *testing.T) {
	files := []extraFile{{name: "bytes.txt", data: "ab\xffc\nliteral \\x61\n"}}
	for _, script := range []string{
		"sed 's/\\xff/Z/' bytes.txt",
		"sed 's/\\\\x61/Z/' bytes.txt",
		"printf 'abc\\n' | sed 's/\\x2e/X/'",
	} {
		t.Run(script, func(t *testing.T) { compareFiles(t, script, files...) })
	}
}
