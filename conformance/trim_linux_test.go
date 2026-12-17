package conformance

import "testing"

// Trimming changes presentation, even when the match includes indentation.
// Match locations stay relative to the original bytes.
func TestLinuxCacheTrim(t *testing.T) {
	for _, args := range []string{
		"-n 'a'", "--no-trim -n 'a'", "-nHb -C1 'a'", "-n --column -C1 'a'",
		"-v -C1 'a'", "--passthru -n 'a'", "--vimgrep -b 'a'", "-o -bn 'a'",
		"--column -bo ' +a|a|^ +$'", "--vimgrep -b ' +a|a|^ +$'",
		"--color=always -n ' +a|a|^ +$'", "--color=always --vimgrep ' +a|a|^ +$'",
		"--color=always --vimgrep -o ' +a|a|^ +$'", "--color=always -v -C1 a",
		"-n --column -r 'Z' ' +a|a|^ +$'", "-n -r '    BB' 'a'",
		"--crlf -n '.*'", "--crlf --color=always '.*'", "--null-data -n 'a'",
		"-M4 -n ' +a|a|^ +$'", "-M4 --column ' +a|a|^ +$'",
		"-M4 --vimgrep ' +a|a|^ +$'", "-M4 --color=always ' +a|a|^ +$'",
		"-M4 --max-columns-preview -n a", "-M4 --max-columns-preview --column a",
		"-M4 --max-columns-preview --color=always a",
		"-M4 --max-columns-preview --vimgrep a", "-M4 --max-columns-preview --vimgrep --color=always a",
		"-M4 --max-columns-preview --column --color=always --colors match:none a",
		"-U -n 'a\\s*\\n\\s*b'", "-U --column 'a\\s*\\n\\s*b'",
		"-U --vimgrep 'a\\s*\\n\\s*b'", "-U --color=always 'a\\s*\\n\\s*b'",
		"-U -o 'a\\s*\\n\\s*b'", "-U -C1 'a\\s*\\n\\s*b'",
		"-n '^[[:space:]]+$'", "--column -x ' +a'", "-o -n '^ +'",
	} {
		t.Run(args, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: "rg --trim " + args + " indent",
				files: []extraFile{{name: "indent", data: "    a    \n    b\n  a\n\t\t x a  \n  \n\va\n\fa\n\ra\n\u00a0a\n \t  a\r\n   "}},
			})
		})
	}
}
