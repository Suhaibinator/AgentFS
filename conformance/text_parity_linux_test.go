package conformance

import "testing"

func TestLinuxCacheTextOperandErrors(t *testing.T) {
	for _, script := range []string{
		"cat 'bad:word' foo]bar 'foo[bar' 'a=1' 'a#b' '#file' '~file'",
		"echo x >'two words'; cat 'two words' >>'two words'",
		"cut -f 1 'missing file'", "nl \"isn't\"", "wc -l 'missing file' a.txt",
		"ls '' \"isn't\" 'missing file'", "echo test | tee 'missing dir/out' saved",
		"head \"isn't\"", "mkdir \"isn't\"; tail \"isn't\"",
		"cat é", "ls é", "head é", "tail é", "wc é",
		"sort dir", "sort a.txt dir b.txt", "sort 'a b'", "sort ''",
		"sort a.txt/sub", "sort dir/../missing", "mkdir 'a b'; sort 'a b'",
		"uniq dir", "uniq a.txt/sub", "uniq missing", "uniq 'a b'", "uniq ''",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
	runOracle(t, oracleCase{linuxMatrix: true, utf8: true, script: "cat é; wc é; head é"})
}

func TestLinuxCachePrintableOperands(t *testing.T) {
	for _, utf8 := range []bool{false, true} {
		for _, script := range []string{
			"cat '👩‍💻.txt' 'no\u00a0break' 'wide\u3000space' 'private\ue000' 'valid\ufffd'",
			"head '👩‍💻.txt' \"isn'\u200dt\" 'no\u00a0break' 'line\u2028break'",
			// The VFS rejects invalid UTF-8 paths. Compare the quoted
			// operands separately from the OS-specific error reason.
			`bad=$(printf '\377'); cat "bad${bad}byte" "isn'${bad}t" 2>&1 | cut -d: -f2`,
		} {
			t.Run(script, func(t *testing.T) {
				runOracle(t, oracleCase{linuxMatrix: true, utf8: utf8, script: script})
			})
		}
	}
}

func TestLinuxCacheLocaleClasses(t *testing.T) {
	for _, script := range []string{
		"grep -n '^[[:space:]]$' spaces",
		"grep -n '^[[:blank:]]$' spaces",
		"grep -n '^\\s$' spaces",
		"grep -n '^\\S$' spaces",
		"grep -on '[^[:space:]]' spaces",
		"grep -E '[[:space:]]+' spaces",
		"sed 's/[[:space:]]/S/g' spaces",
		"sed 's/[[:blank:]]/B/g' spaces",
		"sed 's/\\s/S/g' spaces",
		"LC_ALL=C grep -n '^[[:space:]]$' spaces",
		"LC_ALL=C grep -n '^\\s$' spaces",
		"LC_ALL=C sed 's/[[:space:]]/S/g' spaces",
	} {
		t.Run(script, func(t *testing.T) {
			// Include non-breaking spaces and next-line, which glibc does
			// not classify as whitespace in C.UTF-8.
			runOracle(t, oracleCase{linuxMatrix: true, utf8: true, script: script, files: []extraFile{{
				name: "spaces", data: " \n\t\n\v\n\f\n\r\n\u0085\n\u00a0\n\u1680\n\u2003\n\u2007\n\u2009\n\u2028\n\u2029\n\u202f\n\u205f\n\u2060\n\u3000\n",
			}}})
		})
	}
}

func TestLinuxCachePrintableClasses(t *testing.T) {
	// C.UTF-8 puts alphabetic marks and symbols in [:alpha:]. Other
	// combining marks, including the acute accent, belong to [:punct:].
	const glyphs = "a\n1\n \n!\n\t\n\u0085\n\u00a0\n\u00ad\n\u2007\n\u2028\n\u2029\n\u202f\n\u3000\né\nÉ\n١\n７\n界\n，\n🌈\n" +
		"\u093e\n\u0301\n\u0345\n\u05b0\n\u094d\nⒶ\nⅣ\nx\u093e\nx\u0301\n" +
		"ⓐ\nⅳ\nǅ\nǈ\nǋ\nǲ\nʕ\nᵈ\n🄰\n\u1f88\n\U00016ea0\n"
	for _, utf8 := range []bool{false, true} {
		for _, script := range []string{
			`grep -n '^[[:print:]]$' glyphs`, `grep -n '^[[:graph:]]$' glyphs`,
			`grep -n '^[[:punct:]]$' glyphs`, `grep -n '^[[:cntrl:]]$' glyphs`,
			`grep -n '^[[:alpha:]]$' glyphs`, `grep -n '^[[:digit:]]$' glyphs`,
			`grep -n '^[[:upper:]]$' glyphs`, `grep -n '^[[:lower:]]$' glyphs`,
			`grep -in '^[[:upper:]]$' glyphs`, `grep -in '^[^[:lower:]]$' glyphs`,
			`sed 's/[[:upper:]]/U/g; s/[[:lower:]]/l/g' glyphs`,
			`for c in Ⓐ ⓐ Ⅳ ⅳ ǅ ʕ ᵈ 🄰; do case "$c" in [[:upper:]]) echo upper;; [[:lower:]]) echo lower;; *) echo other;; esac; done`,
			`grep -n '^[[:alnum:]]$' glyphs`, `grep -n '^\w$' glyphs`, `grep -n '^\W$' glyphs`,
			`grep -nw x glyphs`, `grep -nwo x glyphs`, `sed 's/\b/#/g' glyphs`,
			`printf 'भारत!\n' | sed 's/[[:punct:]]//g'`,
			`sed 's/[[:punct:]]/P/g; s/[[:cntrl:]]/C/g; s/[^[:graph:]]/_/g' glyphs`,
		} {
			t.Run(script, func(t *testing.T) {
				runOracle(t, oracleCase{linuxMatrix: true, utf8: utf8, script: script, files: []extraFile{{
					name: "glyphs", data: glyphs,
				}}})
			})
		}
	}
}

func TestLinuxCacheSedPatternSpace(t *testing.T) {
	for _, script := range []string{
		`printf 'x\n' | sed 's/x/\n/;s/./X/'`,
		`printf 'x\n' | sed -E 's/x/a\nb/;s/a.b/X/'`,
		`printf 'x\n' | sed -e 's/x/a\nb/' -e 's/./X/g'`,
		`sed -n 's/alpha/a\nb/;/^a.b$/p' a.txt`,
		`sed -i 's/alpha/a\nb/;s/^a.b$/changed/' a.txt; cat a.txt`,
		`LC_ALL=C.UTF-8 sed 's/alpha/é\nç/;s/^...$/changed/' a.txt`,
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}

func TestLinuxCacheSedOccurrences(t *testing.T) {
	for _, utf8 := range []bool{false, true} {
		for _, script := range []string{
			`printf 'x\ny\n' | sed 's/x/a\nb/;s/./X/2'`,
			`printf 'x\ny\n' | sed -n 's/x/a\nb/;s/./X/2gp'`,
			`printf 'a1b2c3\n' | sed -En 's/([a-z])([0-9])/\2\1/g 2 p'`,
			`printf 'aaba\nbbb\n' | sed 's/a*/X/2g'`,
			`printf 'aéa\n界x\n' | sed 's/a*/X/2g'`,
			`printf 'é界x\n' | sed -E 's/(a?)/<\1>/g'`,
			`printf 'é界x\n' | sed 's/[a-z]*/X/g'`,
			`printf 'é\n' | sed 's/[a-a]*/X/g'`,
			`printf 'é\n' | sed -E 's/[a-a]{0}x*/X/g'`,
			`printf 'é\n' | sed -E 's/([a-a]|[[:digit:]]){0,0}x*/X/g'`,
			`printf 'é\n' | sed -E 's/[a-a]*[b-b]{0}x*/X/g'`,
			`printf 'é界x\n' | sed -E 's/([\x61-\x61]?)/<\1>/2g'`,
			`printf 'é界x\n' | sed 's/[[:digit:]]*/X/g'`,
			`printf 'é界x\n' | sed 's/[a-]*/X/g'`,
			`printf 'é界x\n' | sed 's/[ab]*/X/g'`,
			`printf 'é\n' | sed 's/a*/X/g'`,
			`printf 'é界x\n' | sed 's/\b/X/g'`,
			`printf 'é界x\n' | sed 's/./<&>/02'`,
			`sed -n '/a/s//X/p2' a.txt`,
			`sed -i 's/a/A/2' a.txt; cat a.txt`,
			`sed -n 's/a/A/2147483647p' a.txt`,
		} {
			t.Run(script, func(t *testing.T) {
				runOracle(t, oracleCase{linuxMatrix: true, utf8: utf8, script: script})
			})
		}
	}
}

func TestLinuxCacheRipgrepWordLineOrder(t *testing.T) {
	for _, script := range []string{
		`rg -xw alpha lines`, `rg -wx alpha lines`,
		`rg -x --word-regexp alpha lines`, `rg -w --line-regexp alpha lines`,
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{{name: "lines", data: "alpha beta\nalpha\nalphabet\n"}}})
		})
	}
}

func TestLinuxCacheSeqLeadingSpace(t *testing.T) {
	for _, script := range []string{
		"seq ' 1' 3", "seq '   3'", "seq 1 ' 2' ' 5'",
		"seq -w '   +001' ' 003'", "seq -w ' -0' ' 2'",
		"seq -ws, ' -02' ' 2' ' 4'", "seq '  3' ' -1' ' 1'",
		"seq '\t1' '\r2' '\f5'", "seq '\v1' 2 '\n3'",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}

func TestLinuxCacheHeadSharedInput(t *testing.T) {
	for _, script := range []string{
		`{ head -n 1 - -; cat; } <a.txt`,
		`{ head -n 1 - b.txt -; cat; } <a.txt`,
		`{ head -n 2 - -; cat; } <a.txt`,
		`{ head -n 1 - - - -; cat; } <a.txt`,
		`{ head -n 1 - -; cat; } <b.txt`,
		`{ head -n 0 - -; cat; } <b.txt`,
		`{ read first; head -n 1 - -; cat; } <a.txt`,
		`printf 'one\ntwo\nthree\n' | { head -n 1 - -; cat; }`,
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}

func TestLinuxCacheWCWords(t *testing.T) {
	for _, script := range []string{
		"wc -w words", "wc -w <words", "cat words | wc -w", "wc -w breaks",
		"LC_ALL=C.UTF-8 wc -w words", "LC_ALL=C.UTF-8 wc -w breaks",
		"POSIXLY_CORRECT=1 wc -w breaks", "LC_ALL=C.UTF-8 POSIXLY_CORRECT=1 wc -w breaks",
		"wc -wmc words", "wc -lwmc breaks", "LC_ALL=C.UTF-8 wc -lwmc breaks",
		"LC_ALL=C.UTF-8 wc -lwmc invalid", "wc -lwmc invalid",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "words", data: "a\u2003b\n"},
				{name: "breaks", data: "a\u00a0b\u0085c\u2007d\u202fe\u2060f\u2028g\u3000h\n"},
				{name: "invalid", data: "a\xffb\n\xff \u00a0\n"},
			}})
		})
	}
}

func TestLinuxCacheWCColumns(t *testing.T) {
	for _, script := range []string{
		"wc a.txt", "wc <a.txt", "wc", "wc -wc a.txt", "wc -ww a.txt", "wc -l a.txt b.txt",
		"wc empty", "wc -lc a.txt b.txt empty", "wc -cw .", "wc -w .",
		"wc a.txt missing b.txt 2>&1", "wc a.txt dir b.txt 2>&1", "wc missing",
		"wc /dev/null", "wc /dev/null a.txt", "wc - <a.txt", "wc -wc - - <a.txt", "{ read first; wc -wc; } <b.txt",
		"cat a.txt | wc", "printf x | wc -wmc - b.txt", "wc -wmc a.txt - </dev/null",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}

// These cases differ on BSD. The Linux command contract follows GNU
// tools, including the descriptor position visible to a subsequent cat.
func TestLinuxCacheGNUTextBehavior(t *testing.T) {
	for _, script := range []string{
		"grep -x alpha binary", "grep -cx alpha binary",
		"grep -r delta", "grep -r delta .",
		"{ head -n 1; cat; } <<'EOF'\nfirst\nsecond\nEOF\n",
		"{ tail -n 0; cat; } <a.txt",
		"uniq b.txt", "printf 'alpha' | uniq",
		"printf 'a\\nB\\n' | sort", "printf 'a\\nB\\n' | LC_ALL=C.UTF-8 sort",
		"printf 'alpha\\nalpha\\n' | uniq -du", "printf 'alpha\\nalpha\\n' | uniq -ud",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "binary", data: "alpha\x00alpha\n"},
			}})
		})
	}
}
