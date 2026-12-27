package conformance

import "testing"

func TestLinuxCacheFindRanges(t *testing.T) {
	runOracle(t, oracleCase{linuxMatrix: true, utf8: true,
		script: "mkdir batch; cd batch; echo keep >я.txt; find . -iname '[а-Я].txt' -print -delete; cat я.txt",
	})

	var files []extraFile
	for _, stem := range []string{"a", "x", "Z", "İ", "K", "É", "é", "ÿ", "Ā", "А", "а", "Я", "я", "界a", "界x", "界é"} {
		files = append(files, extraFile{name: "glyphs/" + stem + ".txt"})
	}
	for _, utf8 := range []bool{false, true} {
		for _, script := range []string{
			"find glyphs -iname '[a-Z].txt'", "find glyphs -iname '[à-Ö].txt'",
			"find glyphs -iname '[ÿ-Ā].txt'", "find glyphs -iname '[Ā-Ā].txt'",
			"find glyphs -iname '[İ-İ].txt'", "find glyphs -name '[а-я].txt'",
			"find glyphs -iname '[аЯ].txt'", "find glyphs -iname '[а-Яx].txt'",
			"find glyphs -ipath 'GLYPHS/[!а-Я].TXT'",
			// A leading ? consumes 界 only in wide mode. Without it the
			// byte fallback can also match x in [a-Я]. A trailing ? can
			// consume the second byte of а after its first matches.
			"find glyphs -iname '?[a-Я].txt'", "find glyphs -iname '[a-Я].txt'",
			"find glyphs -iname '[а-Я]?.txt'",
		} {
			t.Run(script, func(t *testing.T) {
				runOracle(t, oracleCase{linuxMatrix: true, utf8: utf8, files: files,
					script: "set -o pipefail; " + script + " | sort",
				})
			})
		}
	}
}
