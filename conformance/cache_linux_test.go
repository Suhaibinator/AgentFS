package conformance

import (
	"strings"
	"testing"
)

// Single-file commands keep defined ordering. Where traversal order is
// unspecified, sort in both shells with pipefail enabled.
func TestLinuxCacheMatrix(t *testing.T) {
	for _, script := range []string{
		"set -o pipefail; rg -n alpha . | sort",
		"set -o pipefail; grep -rn alpha . | sort",
		"rg -q alpha .",
		"rg -v -n alpha a.txt",
		"rg -l --hidden hidden .",
		"rg -i 'ÉCOLE' utf8",
		"rg -n '^alpha' bom",
		"rg -a alpha binary",
		"rg alpha binary",
		"rg -F absent .",
		"grep -rq absent .",
		"printf 'first\\nlast\\n' | rg -n last",
		"grep -En '^a.+a$' < a.txt > hits; cat hits",
		"echo '*.txt' > .ignore; echo '!a.txt' > .rgignore; set -o pipefail; rg -l alpha . | sort",
		"mkdir .git; echo 'dir' > .gitignore; rg -l delta .",
		"rg -j1 -n -C1 beta a.txt b.txt",
		"grep -n -B1 -A1 beta a.txt b.txt",
		"rg -nHC1 hit context",
		"rg --after-context=1 -B1 --context-separator=gap -n hit context",
		"grep -n -C0 hit context",
		"rg -A1 -C2 -m1 hit context",
		"rg -n -A3 -m1 alpha a.txt",
		"grep -n -A3 -m1 alpha a.txt",
		"rg --max-count 1 -oc a a.txt",
		"rg -m0 alpha a.txt",
		"rg -C3 -o et a.txt",
		"rg -n -g '*.txt' -g '!dir/**' alpha .",
		"rg --files -g '*.txt' | sort",
		"rg --files --sort path", "rg --files --sort-files",
		"rg --files --sortr path a.txt b.txt dir", "rg --files --sort path b.txt a.txt",
		"echo alpha >dir.txt; rg --sortr path -l alpha .",
		"echo alpha >dir/new; rg --sort modified -l alpha dir",
		"echo alpha >dir/new; rg --sortr modified --files dir",
		"echo alpha >new; rg --sort modified -n alpha new a.txt",
		"touch a.txt; rg --sortr modified --files b.txt a.txt",
		"touch a.txt; rg --sort modified --files a.txt dir/a.txt",
		"rg --sort path -l alpha missing a.txt", "rg --sort unknown alpha a.txt",
		"printf alpha | rg --sortr path -l alpha - a.txt b.txt",
		"printf alpha | rg --sort modified -l alpha - a.txt",
		"rg --files -l alpha a.txt", "rg -l --files a.txt",
		"rg --files --count-matches a a.txt", "rg --type-list -c alpha a.txt",
		"rg --files --files-without-match alpha b.txt", "rg --type-list --files a.txt",
		"rg --files --stats a.txt", "rg --files --no-json a.txt",
		"rg -uu --files --sort path",
		"rg --files -g 'missing*'",
		"rg --files -g 'dir/**' --sort path",
		"rg --files --iglob 'A.TXT' --sort path",
		"rg --files -g '*.{txt,md}' --sort path",
		"rg --files -0 -t txt --sort path",
		"rg --files --type-not txt -d 1 --sort path",
		"rg --files --type notatype",
		"rg --files --max-depth=0 .",
		"rg --files -",
		"echo '*.txt' > .ignore; rg -g '*.txt' --sort path -l alpha",
		"echo '*.txt' > .ignore; rg --no-ignore-dot -t txt -n --sort path alpha",
		"echo '*.txt' > .gitignore; rg --no-require-git --files -t txt",
		"echo '*.txt' > .ignore; rg -n -g '!*.txt' alpha a.txt",
		"rg -j1 --sort path -g '*.txt' -g '!b.txt' -n0 alpha .",
		"rg -o 'al|alpha' a.txt",
		"rg -o 'a{ 1, 2 }' a.txt",
		`rg -a '\x00' binary`,
		"rg -n '\\balpha\\b' a.txt",
		"rg -S 'école' utf8",
		"rg -i -S 'Alpha' a.txt",
		"rg -i -o '\\bécole\\b' utf8",
		"rg -o 'a\\B' a.txt",
		"rg -own alpha a.txt",
		"rg --count-matches a a.txt", "rg --count-matches '' b.txt",
		"rg --count-matches '$' b.txt", "rg --column '$' b.txt", "rg -on '$' b.txt",
		"rg -n -r X '$' b.txt", "printf gamma | rg --count-matches '$'",
		"rg -co a a.txt",
		"rg -c --include-zero absent a.txt",
		"rg -Nn -e alpha -e gamma a.txt b.txt | sort",
		"rg --afs-unknown alpha",
		"grep --afs-unknown alpha",
		"grep -EF alpha a.txt", "grep --binary-files=unknown alpha binary",
		"grep -Ic alpha binary", "grep --binary-files=without-match alpha binary",
		"grep -L alpha a.txt", "grep -L alpha b.txt", "grep -LZ alpha a.txt b.txt",
		"grep -lL alpha a.txt b.txt", "grep -Ll alpha a.txt b.txt",
		"rg --files-without-match alpha a.txt", "rg --files-without-match alpha b.txt",
		"rg --files-without-match -0 --sort path alpha .",
		"rg --files-without-match -q alpha b.txt",
		"grep --include='*.go' alpha a.txt", "grep --exclude='*.txt' alpha a.txt",
		"grep --extended-regexp 'al(pha)' a.txt",
		"set -o pipefail; grep -rIl --include='*.txt' --exclude='b.*' beta . | sort",
		"set -o pipefail; grep -rIl --exclude='*.txt' --include=a.txt alpha . | sort",
		"set -o pipefail; grep --recursive -In --exclude-dir=dir alpha . | sort",
		"grep --exclude-dir=dir -r alpha dir",
		"rg alpha missing",
		"grep alpha missing",
		"set -o pipefail; rg -L alpha dir | sort",
		"rg --files --follow --sort path dir",
		"set -o pipefail; grep -R alpha dir | sort",
		"set -o pipefail; grep -r alpha dir | sort",
		"set -o pipefail; rg --no-follow alpha dir | sort",
		"cat dir/link", "cat < dir/link", "cat dir/dangling",
		"rg -n alpha dir/link", "rg alpha dir/dangling", "rg --files dir/link",
		"grep -rn alpha dir/link", "grep alpha dir/dangling",
		"echo private >a.txt; cat dir/link; rg -n private dir/link",
		"tree -L 1 .", "tree dir", "tree -d dir", "tree emptydir", "tree missing",
		"tree --noreport --charset UTF-8 -n -N dir",
		"cat missing",
		"cat dir",
		"not_installed",
		"grep -q absent .",
		"echo ok\nnot_installed",
		"cat < missing",
		"echo text > dir",
		"ls missing",
		"rg -n delta dir; cat a.txt > saved; echo beta >> saved; grep -c beta saved",
		"echo new > a.txt; rm b.txt; echo new > fresh; set -o pipefail; rg -n new . | sort; ls -1",
		"rg -l delta dir; rm -r dir; mkdir dir; echo restored >dir/new; rg -n restored dir",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, links: true, files: []extraFile{
				{name: "context", data: "x\n1\n2\nhit\n4\n5\n6\n7\nhit\n9\n10\n"},
				{name: "utf8", data: "École\n"}, {name: "bom", data: "\ufeffalpha\n"}, {name: "binary", data: "alpha\x00beta\n"},
			}})
		})
	}
}

func TestLinuxCacheBetweenCalls(t *testing.T) {
	runOracle(t, oracleCase{linuxMatrix: true, calls: []string{
		"rg -l gamma .; echo private >a.txt; rm b.txt; echo private >fresh",
		"cat <fresh; set -o pipefail; rg -n private . | sort; ls -1",
	}})
}

func TestLinuxCacheMultiline(t *testing.T) {
	for _, script := range []string{
		`rg 'a\nb' multi`,
		`rg -Un 'a\nb' multi`,
		`rg --multiline -oHn 'a\nb|beta' multi`,
		`rg -Un '^alpha\nbeta' multi`,
		`rg -Un -x 'alpha\nbeta' multi`,
		`rg -Un -w 'alpha\nbeta' multi`,
		`rg -Un -m1 'alpha\nbeta' multi`,
		`rg -Un -C1 'a\nb' multi`,
		`rg -Unv 'a\nb' multi`,
		`rg -Uc 'a\nb|beta' multi`,
		`rg -Uvc 'a\nb' multi`,
		`rg -Uc 'a' multi`,
		`rg -U --count-matches 'a' multi`,
		`rg -U --multiline-dotall -n 'alpha.*beta' multi`,
		`rg -U -n '(?s)alpha.*?beta' multi`,
		`rg -U -o '\n' multi`,
		`rg -U -n '\n' multi`,
		`rg -U -n 'alpha\n' multi`,
		`rg -U --no-multiline 'a\nb' multi`,
		`rg -U -q 'a\nb' multi`,
		`rg -U -l 'a\nb' multi`,
		`rg -Un --sort path 'a\nb' .`,
		`rg -Un 'a\nb' multi-bin`,
		`printf 'line1\nline2\n' | rg -Un '1\nline'`,
		"rg -UnF 'alpha\nbeta' multi",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "multi", data: "foo start\nalpha\nbeta test beta\ngamma\nalpha\nbeta\nlast\n"},
				{name: "multi-bin", data: "alpha\nbeta\x00end"},
			}})
		})
	}
}

func TestLinuxCacheRegexErrors(t *testing.T) {
	for _, script := range []string{
		`rg '[' a.txt`, `rg '(' a.txt`, `rg ')' a.txt`, `rg '*' a.txt`,
		`rg '[z-a]' a.txt`, `rg -e foo -e '[' a.txt`, `rg '^a\b[' a.txt`,
		`rg '(?=a)' a.txt`, `rg '(?<!a)' a.txt`, `rg '(.)\1' a.txt`,
		`rg '\q' a.txt`, `rg '\Qx\E' a.txt`, `rg '\p{Bogus}' a.txt`,
		`rg 'a{2x}' a.txt`, `rg 'a{1,w}' a.txt`, `rg 'a{4' a.txt`, `rg 'a{w}' a.txt`, `rg 'a{2,1}' a.txt`,
		`rg '\x00' a.txt`, `rg -a '\x00' a.txt`,
		`grep '[' a.txt`, `grep '[a' a.txt`, `grep '[z-a]' a.txt`,
		`grep -E '(' a.txt`, `grep '\1' a.txt`, `grep '[[:xyz:]]' a.txt`,
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}

func TestLinuxCacheMatchLocations(t *testing.T) {
	for _, script := range []string{
		"rg --column alpha positions", "rg --column -N alpha positions",
		"rg --column -o alpha positions", "rg --column -v alpha positions",
		"rg -b alpha positions", "rg -nbH alpha positions", "rg -nbo alpha positions",
		"rg --column -nboH alpha positions", "rg --column -nHb -C1 alpha positions",
		"rg --column -nboH alpha bom", "rg -b --no-byte-offset alpha positions",
		"rg --vimgrep alpha positions", "rg --vimgrep -o alpha positions",
		"rg --vimgrep --no-filename alpha positions", "rg --vimgrep --no-column alpha positions",
		"rg -j1 --heading -n alpha positions bom", "rg -j1 --heading -nC1 alpha positions bom",
		"rg --heading -Hn alpha positions", "rg --heading -n alpha positions",
		"rg --heading --sort path -H -0 alpha positions", "rg --no-heading -Hn alpha positions",
		`rg -Uno --column -b 'ha\nend' positions`, `rg -Un --column -b 'ha\nend' positions`,
		"grep -nHb -C1 alpha positions", "grep -onHb alpha positions",
		"grep --byte-offset -n -B1 last positions",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "positions", data: "start\né alpha alpha\nend\nlast alpha\n"},
				{name: "bom", data: "\ufeffone alpha\ntest alpha\n"},
			}})
		})
	}
}

func TestLinuxCacheEncodings(t *testing.T) {
	for _, script := range []string{
		"rg -n '^alpha' le", "rg -n '^alpha' be", "rg -n '^alpha' <le",
		"rg --sort path -n '^alpha' .", "rg -i -b --column école le",
		"rg -E UTF-16LE '^alpha' unmarked", "rg --encoding=utf-16be alpha le",
		"rg -Eutf-8 alpha be", "rg --encoding=none alpha le", "rg --encoding=none alpha utf8",
		"rg --no-encoding alpha le", "rg --encoding=latin1 école latin",
		"rg --encoding=unknown alpha le", "rg -n -Eutf-8 . invalid", "rg -n . invalid",
	} {
		t.Run(script, func(t *testing.T) {
			const little = "a\x00l\x00p\x00h\x00a\x00\n\x00\xc9\x00c\x00o\x00l\x00e\x00\n\x00"
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "le", data: "\xff\xfe" + little}, {name: "unmarked", data: little},
				{name: "be", data: "\xfe\xff\x00a\x00l\x00p\x00h\x00a\x00\n"},
				{name: "utf8", data: "\ufeffalpha\n"}, {name: "latin", data: "\xe9cole\n"},
				{name: "invalid", data: "\xffabc\xf9\na\n"},
			}})
		})
	}
}

func TestLinuxCachePatternFiles(t *testing.T) {
	for _, script := range []string{
		"rg -on -f patterns a.txt", "grep -on -f patterns a.txt",
		"rg -o -f patterns -e alpha a.txt", "rg -o -e alpha -f patterns a.txt",
		"rg --file=patterns -n a.txt", "grep --file=patterns -n a.txt",
		"rg -f empty a.txt", "grep -f empty a.txt", "grep -v -f empty a.txt",
		"rg -f missing a.txt", "grep -f missing a.txt", "rg -f dir a.txt",
		"rg -f invalid a.txt", "rg -f", "grep -f",
		"echo alpha | rg -n -f - a.txt", "echo alpha | grep -n -f - a.txt",
		"echo alpha | rg -f - --sort path", "echo alpha | rg -f - -",
		"echo gamma >patterns; rg -n -f patterns b.txt",
		"echo alpha >patterns; rg -f patterns <a.txt",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "patterns", data: "alph\r\neta\n"}, {name: "invalid", data: "ok\nhi\xff!\n"},
			}})
		})
	}
}

func TestLinuxCacheIgnoreFiles(t *testing.T) {
	for _, script := range []string{
		"echo '[z-a].txt' > .ignore; rg --sort path -l alpha .",
		"echo '[z-a].txt' > .ignore; rg --sort path -l delta dir",
		"echo '[z-a].txt' > dir/.ignore; rg --sort path -l alpha .",
		"echo '[z-a].txt' > .ignore; rg --no-ignore-messages --sort path -l alpha .",
		"echo '[z-a].txt' > extra; rg --ignore-file extra --sort path -l alpha .",
		"rg -g '[z-a].txt' -l alpha .",
		"echo 'a.txt\t' >.ignore; rg --sort path -l alpha .",
		"echo 'a.txt\u00a0' >.rgignore; rg --sort path -l alpha .",
		"echo 'a.txt\\ ' >.ignore; echo alpha >'a.txt '; rg --sort path -l alpha .",
		"echo 'a.txt\\  ' >.ignore; rg --sort path -l alpha .",
		"echo 'dir\\/' >.ignore; rg --sort path -l alpha .",
		"echo '![z-a]/' >.ignore; rg --sort path -l alpha .",
		"printf '*\\n!\\n' >.ignore; rg --sort path -l alpha .",
		"echo 'tail\\' >extra; rg --ignore-file extra --sort path -l alpha .",
		"rg --sort path -g 'a.txt  ' -l alpha .",
		"rg --sort path -g '!a.txt\\' -l alpha .",
		"rg --sort path -g '#ignored[' -l alpha .",
		"rg --sort path -g '!' -l alpha .",
		"echo '*.{txt,md}' > .ignore; rg --sort path -l alpha .",
		"printf '# test\\n[z-a].txt\\n[missing\\n{bad\\n*.txt\\n' > .ignore; rg --sort path -l alpha .",
		"rg --sort path --ignore-file extra -l alpha .",
		"rg --sort path --ignore-file missing -l alpha .",
		"rg --sort path --ignore-file extra --no-ignore -l alpha .",
		"rg --sort path --ignore-file extra --no-ignore-files -l alpha .",
		"rg --sort path --ignore-file extra --ignore-file more -l alpha .",
		"echo '!a.txt' >.rgignore; rg --sort path --ignore-file extra -l alpha .",
		"echo 'A.TXT' >.ignore; rg --sort path --ignore-file-case-insensitive -l alpha .",
		"rg --sort path -g 'A.TXT' --glob-case-insensitive -l alpha .",
		"mkdir -p .git/info; echo 'a.txt' >.git/info/exclude; rg --sort path -l alpha .",
		"mkdir -p .git/info; echo 'a.txt' >.git/info/exclude; rg --sort path --no-ignore-exclude -l alpha .",
		"mkdir -p .git/info; echo '*.txt' >.git/info/exclude; echo '!a.txt' >.gitignore; rg --sort path -l alpha .",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "extra", data: "*.txt\n"}, {name: "more", data: "!/a.txt\n"},
			}})
		})
	}
}

func TestLinuxCacheRipgrepGlobBytes(t *testing.T) {
	for _, script := range []string{
		"rg --sort path -g '?.out' --files .",
		"rg --sort path -g '??.out' --files .",
		"rg --sort path -g '[é].out' --files .",
		"rg --sort path -g '[é-è].out' --files .",
		"rg --sort path -g 'é/?.out' --files .",
		"rg --sort path --glob-case-insensitive -g 'é.OUT' --files .",
		"echo '?.out' >é/.ignore; rg --sort path --files é",
		"echo '??.out' >.rgignore; rg --sort path -l alpha .",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "x.out", data: "alpha\n"}, {name: "é.out", data: "alpha\n"}, {name: "É.out", data: "alpha\n"},
				{name: "é/x.out", data: "alpha\n"}, {name: "é/é.out", data: "alpha\n"},
			}})
		})
	}
}

func TestLinuxCacheSearchLimits(t *testing.T) {
	for _, script := range []string{
		"rg --passthru -nH alpha data", "rg --passthrough -n absent data",
		"rg --passthru -nv alpha data", "rg --passthru -n -o alpha data",
		"rg --passthru -nm1 alpha data", "rg --passthru -nC1 alpha data",
		"rg -nC1 --passthru alpha data", "rg --passthru -c alpha data",
		"rg --passthru --files-without-match absent data",
		"rg --passthru -nU 'one\\ntwo' data",
		"rg -xw alpha data", "rg -wx alpha data",
		"rg --max-filesize=3 -l alpha data", "rg --max-filesize=3 --files data",
		"rg --max-filesize=0 --sort path --files .",
		"rg --max-filesize=4 --sort path --files .",
		"rg --max-filesize 1K --sort path -l alpha .",
		"printf a > data; rg --max-filesize 1 --sort path -l a .",
		"rg --max-filesize=0 alpha", "rg --max-filesize=2k alpha .",
		"rg --max-filesize=18446744073709551615K alpha .",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "data", data: "one\ntwo\nalpha beta alpha\nthree\nfour\nalpha\nlast\n"},
				{name: "tiny", data: "tiny"}, {name: "empty"},
			}})
		})
	}
}

func TestLinuxCacheLongLines(t *testing.T) {
	for _, script := range []string{
		"rg -nM5 alpha lines", "rg --max-columns=5 -B1 -A1 alpha lines",
		"rg -M0 -n alpha lines", "rg -M3 -n -o alpha lines",
		"rg -M5 -n -o alpha lines", "rg -nM5 --column alpha lines",
		"rg --vimgrep -M5 alpha lines", "rg -M5 --column --max-columns-preview alpha lines",
		"rg -M3 --max-columns-preview -o alpha lines", "rg -M3 --max-columns-preview --column beta lines",
		"rg -nM3 --max-columns-preview --passthru alpha lines",
		"rg -nM1 --max-columns-preview . lines",
		"rg -nM1 --max-columns-preview --no-max-columns-preview . lines",
		"rg -nM3 --max-columns-preview -C2 alpha lines",
		"rg -nM3 --max-columns-preview -v alpha lines",
		"rg -nUM3 'alpha\\nend' lines", "rg -onUM3 'alpha\\nend' lines",
		"rg -Mbad alpha lines",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "lines", data: "e\u0301😆xxü\nalpha beta alpha\n👩‍🔬science\nalpha\nend\nalpha"},
			}})
		})
	}
}

func TestLinuxCacheCharacterClasses(t *testing.T) {
	for _, pattern := range []string{
		"[a-z&&b-d]", "[a-z--b-d]", "[a-z~~b-d]", "[[a]b]", "[a-z&&[^b]]",
		"[^a-z&&b-d]", "[a-z--A]", "[a&&b]", "[^a&&b]", "[[:lower:]&&[^ab]]",
		"[a&&]", "[--a]", "[---a]", "[-]", "[a--]", "[&&a]", "[~~a]", "[[abc]&&[bcd]~~[cde]]", "[a[b-c]d&&[^c]]",
		"[a-z&&[a-z]--[b-d]]", "[[Éé]&&é]", "[[a-c][c-d][d-e]]", "[a-z--A-Z]",
		"(?i)[a-z--A-Z]", "(?i:[a-z--A-Z])", "(?i:[a-z--a])(?-i:[a-z--A])",
		"[a-z~~A-Z]", "[[a-z]--[aeiou]]+", "[[a-z]&&[aeiou]]+",
		`[\p{Greek}&&\pL]`, `[\w--[\d_]]+`, `[[a-z]~~\d]`, `[\d&&[^0-9]]`,
	} {
		for _, flags := range []string{"-o", "-io"} {
			script := "rg " + flags + " '" + pattern + "' classes"
			t.Run(script, func(t *testing.T) {
				runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
					{name: "classes", data: "AaBbCcDdef-!\nÉéΣαΒ5٣_\n"},
				}})
			})
		}
	}
}

func TestLinuxCacheReplacements(t *testing.T) {
	for _, script := range []string{
		"rg -r X alpha source; cat source",
		"rg -r X --column alpha source", "rg -r X --vimgrep alpha source",
		"rg -bor X alpha source", "rg --column -or X alpha source",
		"rg --replace='[$txt:$2:$0:$$]' '(?P<txt>alpha)([0-9]+)' source",
		"rg -or '$txt/$2' '(?<txt>alpha)([0-9]+)' source",
		"rg -r '$1X$3 ${1}X $00 $$ $0 $a' '(a)lpha' source",
		"rg -or '$1' '\\b(alpha)\\d+\\b' source", "rg -wr '$1' '(alpha)\\d+' source",
		"rg -or '$2|$1' '(alpha)([0-9]+)?' source",
		"rg -on -r '' alpha source", "rg -n -r '' alpha source",
		"rg -v -r X alpha source", "rg -c -r X alpha source",
		"rg --passthru -n -r X alpha source",
		"rg -r X -nC1 alpha source", "rg -r '[$0]' -o 'alpha|$' source",
		"rg -n -r X -U 'x\\na' source", "rg -on -r X -U 'x\\na' source",
		"rg -n -r '[$1]' -U '(x\\na)' source", "rg -n -r '[$1]' -o -U '(x\\na)' source",
		"rg -or '$1' 'alpha(\\d+)' source > extracted; cat extracted; cat source",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "source", data: "prefix alpha123 other alpha4 suffix\nx\nabc\nalpha\n"},
			}})
		})
	}
}

func TestLinuxCacheNullData(t *testing.T) {
	for _, script := range []string{
		"rg --null-data alpha a.txt", "rg --null-data -n alpha records",
		"rg --null-data -no alpha records", "rg --null-data -nbH alpha records",
		"rg --null-data -0H alpha records", "rg --null-data -l alpha records",
		"rg --null-data -c alpha records", "rg --null-data --files records",
		"rg --null-data -A1 alpha records", "rg --null-data -B2 alpha records",
		"rg --null-data -n ^beta records", "rg --null-data -n a.b records",
		"rg --null-data -no '\\n' records", "rg --null-data '\\x00' records",
		"rg --null-data -Un 'x\\x00y' records", "rg --null-data -Uon 'x\\x00y' records",
		"rg --null-data --passthru -n alpha records",
		"grep -z alpha a.txt", "grep --null-data -n alpha records",
		"grep -zon alpha records", "grep -zbH alpha records",
		"grep -zc alpha records", "grep -zl alpha records", "grep -zZl alpha records",
		"grep -zA1 alpha records", "grep -zB2 alpha records",
		"grep -z ^beta records", "grep -zon a.b records",
		"printf 'alpha\\000beta\\000' | grep -zn beta",
		"printf 'alpha\\000beta\\000' | rg --null-data -n beta",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "records", data: "alpha\nbeta\x00xx\x00yy\x00zz\x00alpha\x00last"},
			}})
		})
	}
}

func TestLinuxCacheBinaryBuffers(t *testing.T) {
	for _, script := range []string{
		"rg --no-config --no-mmap a buf/file", "rg --mmap a buf/file",
		"rg --mmap -n a buf", "rg --no-mmap -n a buf",
		"rg --mmap --no-mmap a buf/file", "rg --no-mmap --mmap a buf/file",
		"rg --no-mmap --binary a buf", "rg --mmap --binary a buf",
		"rg --no-mmap -m1 a buf/file", "rg --no-mmap -m2 a buf/file",
		"rg --no-mmap -l a buf/file", "rg --no-mmap -c a buf/file",
		"rg --no-mmap -a a buf", "rg --mmap -a a buf",
		"rg --mmap a <buf/file", "rg --no-mmap a <buf/file",
		"cat buf/file | rg --mmap a", "cat buf/file | rg --no-mmap a",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "buf/file", data: "a\nx\x00nothing\n"},
			}})
		})
	}
}

func TestLinuxCacheLateBinaryData(t *testing.T) {
	for _, script := range []string{
		"rg --mmap hit large", "rg --no-mmap hit large",
		"rg --mmap -c hit large", "rg --no-mmap -c hit large",
		"rg --mmap hit large/file", "rg --no-mmap hit large/file",
		"rg --mmap -c hit large/file", "rg --no-mmap -c hit large/file",
		"rg --mmap tail large/file", "rg --no-mmap tail large/file",
		"rg --mmap tail large", "rg --no-mmap tail large",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "large/file", data: "hit\n" + strings.Repeat("x\n", 35000) + "hit\n\x00hit\ntail\n"},
			}})
		})
	}
}

func TestLinuxCacheColors(t *testing.T) {
	for _, script := range []string{
		"rg --color=always alpha a.txt", "rg --color=ansi -nHb a a.txt",
		"rg --color=always --column -H alpha a.txt", "rg --color=always -Hn -C1 beta a.txt",
		"rg --color=always -v -nH -C1 beta a.txt", "rg --color=always -v -nH beta a.txt",
		"rg --color=always --column -b -C1 -H0 beta a.txt",
		"rg --color=always -o a a.txt", "rg --color=always -w -cH alpha a.txt",
		"rg --color=always -l0 alpha a.txt", "rg --color=always --files-without-match empty a.txt",
		"rg --color=always --files -0 --sort path .", "rg --color=always --files -",
		"rg --color=always --type-list", "rg --color=always -n -H --heading a a.txt",
		"rg --color=always --vimgrep a a.txt", "rg --color=always -r X a a.txt",
		"rg --color=always -r '' a a.txt", "rg --color=always -r '$1' '(a)' a.txt",
		"rg --color=always -M2 alpha a.txt", "rg --color=always -M3 --max-columns-preview alpha a.txt",
		"rg --color=always -o -M2 alpha a.txt", "rg --color=always -o -M3 --max-columns-preview alpha a.txt",
		"rg --color=always -o '^' a.txt", "rg --color=always '^' a.txt",
		"rg --color=always -n -U 'a\\nb' a.txt", "rg --color=always -n -U 'a\\nb|l' a.txt",
		"rg --color=always -no -U 'a\\nb' a.txt", "rg --color=always -H alpha binary",
		"printf 'aaaa-aa\\n' | rg --color=always a", "printf 'aa\\n' | rg --color=always -o a",
		"rg --color=always -nH alpha a.txt >saved; cat saved",
		"rg --color=auto alpha a.txt", "rg --color=never alpha a.txt",
		"rg --color=always --color=auto alpha a.txt", "rg --color=bad alpha a.txt",
		"rg --pretty --sort path beta a.txt b.txt", "rg -p --color=never --sort path beta a.txt b.txt",
		"rg -p --no-heading --sort path beta a.txt b.txt", "rg -p -N --sort path beta a.txt b.txt",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "binary", data: "alpha\x00beta\n"},
			}})
		})
	}
}

// A malformed byte is distinct from the UTF-8 encoding of U+FFFD. The
// selected line still contains its original bytes, even if only part of it
// matched. Explicit UTF-8 decoding replaces errors before searching.
func TestLinuxCacheInvalidUTF8(t *testing.T) {
	for _, script := range []string{
		"rg -n . bad", "rg -no . bad", "rg -nov . bad", "rg -nob --column . bad",
		"rg -n 'a.b' bad", "rg -no '[^a]' bad", "rg -no '^.$' bad", "rg -nv '^.*$' bad",
		"rg -no '�' bad", "rg -Fno '�' bad", "rg --count-matches . bad",
		"rg -nw a bad", "rg -nwo a bad", "rg -n -o '\\ba\\b' bad", "rg -nbo '\\B' bad",
		"rg -n -o '\\b{start-half}a' bad", "rg -n -o 'a\\b{end-half}' bad",
		"rg -n -o '\\b{start}a\\b{end}' bad", "rg -no '\\W' bad",
		"rg -n -r '<$1>' '(.)' bad", "rg -noU 'a.\\nb' bad", "rg -noU 'a\\nb' bad",
		"rg -no -Eutf-8 . bad", "rg -no -Eutf-8 '�' bad", "rg -no --encoding=none . bad",
		"rg -no . <bad", "rg -n 'a.b' bad | cat", "rg -n . onlybad", "rg -q . onlybad",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script, files: []extraFile{
				{name: "bad", data: "\xffa\xe2A\x83b\n�\n\xff\né\na\xffb\na\xff\nb\na\nb\na b\n\xffa\na�b\n"},
				{name: "onlybad", data: "\xff\n\x83\n\xe2"},
			}})
		})
	}
}
