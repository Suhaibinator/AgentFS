//go:build darwin || linux

package conformance

import (
	"runtime"
	"testing"
)

func TestXargsConformance(t *testing.T) {
	for _, script := range []string{
		"printf 'a.txt\\ndir/a.txt\\n' | xargs -n 1 cat",
		"printf 'two words\\000a.txt\\000' | xargs -0 cat",
		"printf 'one two\\nthree\\n' | xargs -I{} printf '<%s>\\n' 'path/{}'",
		"printf '%s\\n' \"'two words' a.txt\" | xargs cat",
	} {
		t.Run(script, func(t *testing.T) { compareStatus(t, script) })
	}
	if runtime.GOOS != "linux" {
		return
	}
	for _, script := range []string{
		"printf 'a b\\nc\\n' | xargs -n2",
		"xargs echo once <empty; xargs --no-run-if-empty echo never <empty",
		"printf 'one\\000\\000two three' | xargs --null --max-args=2 printf '<%s>'",
		"printf ' one two  \\n\\nthree\\n' | xargs --replace=@ printf '<%s>' '@.@'",
		"printf '%s' \"''\" | xargs -r echo; printf '%s' \"'' \" | xargs -r echo",
		"printf '%s' \"one '\" | xargs -r echo",
		"printf '%s' \"one 'bad\" | xargs printf '<%s>'",
		"printf 'missing a.txt' | xargs -n1 cat",
		"printf 'one two\\n' | xargs -n 1 -I{} echo '{}'",
		"printf 'one two\\n' | xargs -I{} -n 2 echo '{}'",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{script: script, linuxMatrix: true})
		})
	}
	runOracle(t, oracleCase{
		linuxMatrix: true, prime: true,
		script: "rg -0 -l OldName . | xargs -0 -r sed -i 's/OldName/NewName/g' --; cat 'two words.go' 'line\nbreak.go'",
		files: []extraFile{
			{name: "two words.go", data: "func OldName() {}\n"},
			{name: "line\nbreak.go", data: "OldName()\n"},
			{name: "other.go", data: "OtherName()\n"},
		},
	})
}
