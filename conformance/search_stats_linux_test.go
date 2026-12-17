package conformance

import (
	"regexp"
	"testing"
)

// Ignore only the measured durations. Keep their unit, six fractional
// digits, labels, every byte count, diagnostics, status and resulting tree.
func TestLinuxCacheStatistics(t *testing.T) {
	duration := regexp.MustCompile("(?m)^[0-9]+[.][0-9]{6} seconds")
	for _, script := range []string{
		"rg --stats --no-unicode -bo . loc", "rg --stats -bo '(?-u).' loc",
		"printf 'é\\n' | rg --stats --no-unicode -ob .",
		"printf '   first\\n  second\\n' | rg --stats --trim --column -C1 first",
		"rg --stats --path-separator '|' --field-match-separator ' = ' --field-context-separator '!' -nHB1 alpha dir/a.txt",
		"printf 'alpha\\r\\nbeta\\nalpha\\n' | rg --crlf --stats 'alpha$'",
		"printf 'alpha\\r\\nbeta\\nalpha\\n' | rg --crlf --stats -o 'alpha$'",
		"printf 'alpha\\r\\nbeta\\nalpha\\n' | rg --crlf --stats -C1 'alpha$'",
		"printf 'alpha\\r\\nbeta\\nalpha\\n' | rg --crlf --stats -U 'alpha\\r?\\nbeta'",
		"printf 'alpha\\r\\nbeta\\nalpha\\n' | rg --crlf --stats -U --column 'alpha$'",
		"printf 'alpha\\r\\nbeta\\nalpha\\n' | rg --crlf --stats -U -o 'alpha\\r\\nbeta'",
		"printf '\\033[0malpha\\n' | rg --color=always --stats alpha",
		"rg --color=always --colors column:fg:0x80 --colors match:bg:0,255,255 --stats --column -bH a a.txt",
		"rg --color=always --colors match:none --colors line:none --stats -nH a a.txt",
		"rg --color=always --stats -nH a a.txt", "rg --color=always --stats -cH a a.txt",
		"rg --pretty --stats --sort path beta a.txt b.txt", "rg --color=always --stats -v -C1 beta a.txt",
		"rg --stats -M2 a a.txt", "rg --stats -M2 --max-columns-preview a a.txt",
		"rg --stats --color=always --colors match:none -M2 --max-columns-preview a a.txt",
		"rg --stats --color=always --colors match:none --vimgrep -M2 --max-columns-preview a a.txt",
		"rg --stats --color=always --vimgrep -M2 --max-columns-preview a a.txt",
		"rg --color=always --colors match:none --stats -U 'a\\nb' a.txt",
		"rg -U --stats --vimgrep 'a\\nb' a.txt", "rg -U --stats --vimgrep -o 'a\\nb' a.txt",
		"rg -U --stats --vimgrep -M2 'a\\nb|a' a.txt",
		"rg -U --stats --vimgrep --color=always 'a\\nb|a' a.txt",
		`rg -U --stats -m1 'a\nb|h' loc`,
		`rg -U --stats -m1 -C1 'a\nb|h' loc`,
		`rg -U --stats -m1 -C2 'a\nb' loc`,
		`rg -U --stats -m2 -c 'a\nb|h' loc`,
		`rg -U --stats -vm1 'a\nb' loc`,
		`rg -U --stats -vm1 -A1 'a\nb' loc`,
		`rg -U --stats -vb -C1 --vimgrep --color=always 'a\nb|h|m' loc`,
		"rg --stats alpha a.txt", "rg --stats absent a.txt",
		"rg --stats -n -o a a.txt", "rg --stats -v alpha a.txt",
		"rg --stats -m1 -A1 . a.txt", "rg --stats --no-mmap -m1 alpha a.txt",
		"rg --stats -nC1 beta a.txt", "rg --stats -m1 -A1 alpha a.txt",
		"rg --stats -j1 alpha a.txt b.txt", "rg --stats --sort path -g '*.txt' alpha .",
		"rg --stats -j1 -l alpha a.txt b.txt", "rg --stats -j1 -c alpha a.txt b.txt",
		"rg --stats -j1 -q alpha a.txt b.txt", "rg --stats -c --include-zero absent a.txt",
		"rg --stats --files-without-match alpha b.txt", "rg --stats alpha missing",
		"rg --stats -U 'a\\nb' a.txt", "rg --stats alpha binary",
		"rg --stats -g binary alpha .", "rg --stats --no-stats alpha a.txt",
		"printf 'aa\\n' | rg --stats a",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "loc", data: "foo start\nalpha\nbeta test beta\ngamma\nalpha\nbeta\nlast\n"},
				{name: "binary", data: "alpha\x00beta\nalpha2\n"},
			}, normalize: func(s string) string { return duration.ReplaceAllString(s, "TIME seconds") }})
		})
	}
}

// Ripgrep reports the same duration in seconds, nanoseconds and rounded
// human-readable form. Preserve the event schema, order and field types.
func TestLinuxCacheJSON(t *testing.T) {
	human := regexp.MustCompile("\"human\":\"[0-9]+[.][0-9]{6}s\"")
	number := regexp.MustCompile("(\"(?:secs|nanos)\":)[0-9]+")
	times := func(s string) string {
		s = human.ReplaceAllString(s, "\"human\":\"TIME\"")
		return number.ReplaceAllString(s, "${1}0")
	}
	for _, script := range []string{
		"rg --json --no-unicode . invalid", "rg --json -o '(?-u)\\xFF' invalid",
		"rg --json --no-unicode -o . markup", "rg --json . invalid",
		"printf '   first\\n  second\\n' | rg --json --trim --column -C1 first",
		"rg --json --path-separator '|' --field-match-separator ' = ' --field-context-separator '!' -nHB1 alpha dir/a.txt",
		"printf 'alpha\\r\\nbeta\\nalpha\\n' | rg --crlf --json 'alpha$'",
		"printf 'alpha\\r\\nbeta\\nalpha\\n' | rg --crlf --json -o 'alpha$'",
		"printf 'alpha\\r\\nbeta\\nalpha\\n' | rg --crlf --json -C1 'alpha$'",
		"printf 'alpha\\r\\nbeta\\nalpha\\n' | rg --crlf --json -U 'alpha\\r?\\nbeta'",
		"printf 'alpha\\r\\nbeta\\nalpha\\n' | rg --crlf --json -U --column 'alpha$'",
		"printf 'alpha\\r\\nbeta\\nalpha\\n' | rg --crlf --json -U -o 'alpha\\r\\nbeta'",
		"rg --json --files a.txt", "rg --files --json alpha a.txt",
		"rg --type-list --json alpha a.txt", "rg --files --json --no-json alpha a.txt",
		"rg --json --color=always --colors match:fg:green alpha a.txt",
		"rg --json --colors match:fg:bad alpha a.txt",
		"rg --json --color=always alpha a.txt", "rg -p --json alpha a.txt",
		"rg -U --json --vimgrep 'a\\nb' a.txt",
		`rg -U --json -m1 'a\nb|h' loc`,
		`rg -U --json -m1 -A1 'a\nb' loc`,
		`rg -U --json -m1 -A2 'a\nb' loc`,
		`rg -U --json -v -C1 'a\nb|h' loc`,
		`rg -U --json -v -C1 'a\n' loc`,
		"rg --json alpha a.txt", "rg --json absent a.txt",
		"rg --json -n -o a a.txt", "rg --json -N -r ignored alpha a.txt",
		"rg --json -v alpha a.txt", "rg --json -v -C1 alpha a.txt",
		"rg --json -C1 beta a.txt", "rg --json -m1 -A1 alpha a.txt",
		"rg --json -j1 alpha a.txt b.txt", "rg --json --sort path -g '*.txt' alpha .",
		"rg --json -j1 -q alpha a.txt", "rg --json -j1 -q absent a.txt",
		"rg --json -I --heading -0 alpha a.txt", "rg --json alpha missing",
		"rg --json -U 'a\\nb' a.txt", "rg --json -U '\\n' a.txt",
		"rg --json --passthru alpha a.txt", "rg --json --passthru absent a.txt",
		"rg --json alpha binary", "rg --json -a alpha binary",
		"rg --json -g binary alpha .", "rg --json alpha invalid",
		"rg --json alpha bom", "rg --json alpha markup", "rg --json -i école markup",
		"rg --json --null-data alpha binary", "rg --json -e '' b.txt", "rg --json '$' b.txt",
		"rg --json -m1 -A1 . a.txt", "rg --json -U -C1 'a\\nb' a.txt",
		"rg --json -e '(' a.txt", "rg --json 'gamma$' b.txt",
		"rg --json --no-json alpha a.txt", "rg --json -c alpha a.txt",
		"rg -c --json alpha a.txt", "rg --json -l alpha a.txt",
		"printf 'aa\\n' | rg --json a", "rg --json alpha <a.txt",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, normalize: times, files: []extraFile{
				{name: "loc", data: "foo start\nalpha\nbeta test beta\ngamma\nalpha\nbeta\nlast\n"},
				{name: "binary", data: "alpha\x00beta\nalpha2\n"}, {name: "invalid", data: "alpha\xffxy\n"},
				{name: "bom", data: "\ufeffalpha\n"}, {name: "markup", data: "<alpha & École>\n"},
			}})
		})
	}
}
