package conformance

import "testing"

func TestLinuxCacheFindUtilities(t *testing.T) {
	for _, script := range []string{
		"find . -maxdepth 0 -delete", "find -maxdepth 0 -delete -print",
		"find . -maxdepth 1 -name . -delete -print",
		"find ./ -maxdepth 0 -delete", "find dir/. -maxdepth 0 -delete",
		"find dir/.. -maxdepth 0 -delete", "find dir -maxdepth 0 -delete",
		"find dir -delete; find . -maxdepth 0 -delete",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script})
		})
	}
	for _, locale := range []string{"C", "C.UTF-8"} {
		for _, script := range []string{
			"find glyphs -name '?.txt' | sort", "find glyphs -name '??.txt' | sort",
			"find glyphs -name 'é.txt'", "find glyphs -iname 'é.TXT' | sort",
			"find glyphs -path 'glyphs/?.txt' | sort", "find glyphs -ipath 'GLYPHS/??.txt' | sort",
			"find glyphs -name '[é].txt'", "find glyphs -name '[[:alpha:]].txt' | sort",
		} {
			t.Run(locale+"/"+script, func(t *testing.T) {
				runOracle(t, oracleCase{linuxMatrix: true, prime: true, utf8: locale != "C",
					script: "set -o pipefail; " + script, files: []extraFile{
						{name: "glyphs/a.txt"}, {name: "glyphs/é.txt"}, {name: "glyphs/É.txt"},
					}})
			})
		}
	}
}

func TestLinuxCacheMissingEditOperands(t *testing.T) {
	for _, script := range []string{
		"rm -f ''", "rm '' -f", "rm -rf -- '' b.txt", "rm ''", "mkdir -p ''",
		"touch -c ''", "touch --no-create -- '' missing a.txt", "touch '' second",
		"touch -c missing/../a.txt/child", "touch -c dir/missing/../../a.txt/child",
		"touch -c missing/../a.txt", "touch -c missing/../a.txt/child second",
		"touch -c a.txt/child", "touch -c a.txt/child/../file",
		"touch missing/../a.txt/child", "touch a.txt/child", "touch missing/child second",
		"touch a.txt/", "touch -c a.txt/.", "touch missing/",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script})
		})
	}
}
