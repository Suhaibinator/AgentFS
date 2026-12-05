//go:build darwin || linux

package conformance

import (
	"runtime"
	"testing"
)

func TestShellBashScalarParameterTransforms(t *testing.T) {
	tests := []struct{ name, script string }{
		{"short and long prefix and suffix patterns", `AFS_VALUE=src/pkg/file.test.go
printf '<%s>\n' "${AFS_VALUE#*/}" "${AFS_VALUE##*/}" "${AFS_VALUE%.go}" "${AFS_VALUE%%.*}"`},
		{"first and all replacements retain quoting", `AFS_VALUE='a*a a'; AFS_PATTERN='[a]'; AFS_REPLACEMENT='x y'
printf '<%s>\n' "${AFS_VALUE/$AFS_PATTERN/$AFS_REPLACEMENT}" "${AFS_VALUE//$AFS_PATTERN/$AFS_REPLACEMENT}" "${AFS_VALUE/'*'/literal}"`},
		{"anchored replacements and literal anchor", `AFS_VALUE='#dir/file.go'
printf '<%s>\n' "${AFS_VALUE/#'dir'/top}" "${AFS_VALUE/'#'/top}" "${AFS_VALUE/%.go/.txt}"`},
		{"substring and evaluated bounds", `AFS_VALUE=abcdef; AFS_START=1; AFS_COUNT=2
printf '<%s>\n' "${AFS_VALUE:AFS_START+1:AFS_COUNT}" "${AFS_VALUE: -2}" "${AFS_VALUE: -3:1}" "${AFS_VALUE:40}"`},
		{"unset values and empty trim skip operand expansions", `AFS_EMPTY=
printf '<%s>\n' "${AFS_UNSET#$(echo skipped >skip-1)}" "${AFS_EMPTY%$(echo skipped >skip-2)}" "${AFS_UNSET/$(echo skipped >skip-3)/$(echo skipped >skip-4)}"
printf '<%s>\n' "${AFS_EMPTY/a/$(echo ran >out)}"
cat out`},
		{"replacement text expands within the virtual shell", `AFS_VALUE='a and a'
printf '<%s>\n' "${AFS_VALUE//$(echo a; echo ran >>out)/$(echo 'a b')}"
cat out`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runOracle(t, oracleCase{bash: true, exactStatus: true, script: tc.script})
		})
	}
	t.Run("rename files with suffix removal", func(t *testing.T) {
		runOracle(t, oracleCase{bash: true, exactStatus: true,
			script: `for f in *.go; do mv "$f" "${f%.go}.txt"; done; cat expand-one.txt "expand two.txt"`,
			files: []extraFile{
				{name: "expand-one.go", data: "one\n", mode: 0644},
				{name: "expand two.go", data: "two\n", mode: 0644},
			},
		})
	})
	t.Run("upper and lower case", func(t *testing.T) {
		script := `AFS_VALUE=AbCd; printf '<%s>\n' "${AFS_VALUE^^}" "${AFS_VALUE,,}"`
		var reference string
		if runtime.GOOS == "darwin" {
			// macOS ships Bash 3.2. Use equivalent native ASCII transforms
			// there, and exercise Bash's own operators on Linux.
			reference = `AFS_VALUE=AbCd
printf '<%s>\n' "$(printf '%s' "$AFS_VALUE" | /usr/bin/tr 'a-z' 'A-Z')" "$(printf '%s' "$AFS_VALUE" | /usr/bin/tr 'A-Z' 'a-z')"`
		}
		runOracle(t, oracleCase{bash: true, exactStatus: true, script: script, reference: reference})
	})
}
