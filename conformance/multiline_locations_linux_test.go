package conformance

import "testing"

// A multiline search can report one row per line, per match or per
// fragment. In particular, --column and --vimgrep have different origins.
func TestLinuxCacheMultilineLocations(t *testing.T) {
	for _, script := range []string{
		`rg -U --vimgrep 'a\nb' a.txt`,
		`rg -U --vimgrep -b 'a\nb|h' loc`,
		`rg -U --vimgrep -b 'a\nb|a' loc`,
		`rg -U --vimgrep 'a\nbeta\nlast' loc`,
		`rg -U --vimgrep -bo 'a\nbeta\nlast' loc`,
		`rg -U --vimgrep -bo 'a\nb|t' loc`,
		`rg -U --column -bo 'a\nb|t' loc`,
		`rg -U --column -b 'a\nb|t' loc`,
		`rg -U --column -b 'a\nb|h' loc`,
		`rg -U --column -bo 'a\nb|h' loc`,
		`rg -U --heading --vimgrep 'a\nb' loc`,
		`rg -U --vimgrep --heading 'a\nb' loc`,
		`rg --vimgrep --heading alpha a.txt`,
		`rg -U --vimgrep -I 'a\nb|h' loc`,
		`rg -U --vimgrep -N 'a\nb|h' loc`,
		`rg -U --vimgrep --no-column 'a\nb|h' loc`,
		`rg -U --vimgrep -0 'a\nb|h' loc`,
		`rg -U --vimgrep -v 'a\nb' loc`,
		`rg -U --vimgrep -C1 'a\nb|h' loc`,
		`rg -U --vimgrep -m1 'a\nb|h' loc`,
		`rg -U --vimgrep --sort path 'a\nb' a.txt loc`,
		`rg -U --vimgrep --color=always -C1 'a\nb|h' loc`,
		`rg -U --vimgrep --color=always --colors match:none 'a\nb' loc`,
		`rg -U --vimgrep --colors match:fg:green --color=always 'a\nb|t' loc`,
		`rg -U --vimgrep -r X 'a\nb|h' a.txt`,
		`rg -U --vimgrep -br '[$0]' 'a\nb|h' a.txt`,
		`rg -U --vimgrep -M2 'a\nb|h' loc`,
		`rg -U --vimgrep -M2 --max-columns-preview 'a\nb|h' loc`,
		`rg -U --vimgrep -M2 --max-columns-preview --color=always 'a\nb|h' loc`,
		`rg -U --vimgrep -M5 'a\nb|h' loc`,
		`rg -U --vimgrep -M4 'a\nb|a' a.txt`,
		`rg -U --column -M2 'a\nb|a' a.txt`,
		`rg -U --vimgrep -M2 '\n' loc`,
		`rg -U --vimgrep -b '\n' loc`,
		`rg -U --vimgrep -bo '\n' loc`,
		`rg -U --column -b '\n' loc`,
		`rg -U --column -bo 'a\n' loc`,
		`rg -U --vimgrep -b 'a\n' loc`,
		`rg -U --vimgrep -b 'é\n|α' unicode`,
		`rg -U --vimgrep -bo 'é\n|α' unicode`,
		`rg -U --column -bo 'é\n|α' unicode`,
		`printf 'alpha\nbeta' | rg -U --vimgrep -b 'a\nb'`,
		`printf 'alpha\nbeta' | rg -U --vimgrep -bo 'a\nb'`,
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "loc", data: "foo start\nalpha\nbeta test beta\ngamma\nalpha\nbeta\nlast\n"},
				{name: "unicode", data: "déjà é\nthree α and α\n"},
			}})
		})
	}
}
