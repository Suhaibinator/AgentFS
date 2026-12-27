package conformance

import (
	"strings"
	"testing"
)

func TestLinuxCacheZeroLineCounts(t *testing.T) {
	for _, script := range []string{
		"tail -n -0 missing dir",
		"{ tail -n 0 - -; cat; } <a.txt",
		"{ head -n 1; tail --lines=0 missing dir -; cat; } <a.txt",
		"printf 'one\\ntwo\\n' | { tail -n0 - b.txt -; cat; }",
		"{ tail -0 -; cat; } <a.txt",
		"{ tail -n +0 - -; cat; } <b.txt",
		"tail -n +0 dir a.txt",
		"tail -n +1 missing dir b.txt 2>&1",
		"tail -n +2 dir a.txt",
		"head -n 0 dir",
		"head -n 0 dir missing a.txt 2>&1",
		"{ head --lines=+0 missing dir - -; cat; } <a.txt",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
	for _, script := range []string{"head -n0 a.txt b.txt", "tail -n0 a.txt b.txt"} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, denied: "a.txt"})
		})
	}
}

func TestLinuxCacheHeadReadAhead(t *testing.T) {
	// One block fits in a Linux pipe and GNU head's read-ahead buffer.
	// A redirect from a regular file can give back the unprinted suffix.
	block := "first\n" + strings.Repeat("x", 8180) + "\nlast\n"
	for _, script := range []string{
		"cat block | { head -n1; wc -c; }",
		"cat block | { head -n1 - - | wc -c; wc -c; }",
		"{ head -n1 - - | wc -c; wc -c; } <block",
		"{ head -n1; wc -c; } <<EOF\n$(cat block)\nEOF\n",
		"{ head -n1 - - | wc -c; wc -c; } <<EOF\n$(cat block)\nEOF\n",
		// A here-document larger than a pipe after expansion is seekable.
		"{ head -n1; wc -c; } <<EOF\nfirst\n$(printf '%70000s' x)\nEOF\n",
		"{ head -n1 - - | wc -c; wc -c; } <<EOF\nfirst\nsecond\n$(printf '%70000s' x)\nEOF\n",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{{name: "block", data: block}}})
		})
	}
}

func TestLinuxCacheHeadOmitLast(t *testing.T) {
	for _, script := range []string{
		"head -n -1 a.txt empty b.txt",
		"head -n -0 a.txt dir b.txt",
		"{ head -n-1 - -; echo end; cat; } <a.txt",
		"{ head --lines=-1; echo end; cat; } <b.txt",
		"{ head -n -2 - b.txt -; echo end; cat; } <a.txt",
		"{ read first; head -n -1; echo end; cat; } <a.txt",
		"{ head -n -99999999999999999999; echo end; cat; } <a.txt",
		"printf 'one\\ntwo\\nthree' | { head -n -1; echo end; cat; }",
		"{ head -n -1 - -; echo end; cat; } <<EOF\none\ntwo\nthree\nEOF\n",
		"seq 1 25 | head -n -3 | tail -n 4",
		"seq 1 6 | head -n -4 -n 2",
		"seq 1 6 | tail -n +4 -n -2",
		"printf '%4096s' x >f; { head -n -1; wc -c; } <f",
		"printf '%4097s' x >f; { head -n -1; wc -c; } <f",
		"printf '%8193s\\n' x >f; { head -n -1; wc -c; } <f",
		"printf 'one\\n%18000s' x >f; { read line; head -n -1; wc -c; } <f",
		"printf 'one\\n%18000s' x >f; { head -n -1; wc -c; } <f",
		"printf '%22500s' x >f; { head -n -1 - - >/dev/null; wc -c; } <f",
		"printf '%16384s' x >f; { head -n -1; cat | wc -c; } <f",
		"printf 'one\\n%16380s' x >f; { head -n -1; cat | wc -c; } <f",
		"seq 1 2000 >f; { head -n -1 - - >/dev/null; wc -c; } <f",
		"seq 1 2000 >f; { head -n -2000; wc -c; } <f",
		"printf '%5000s' x >f; { head -n -18446744073709551614; wc -c; } <f",
		"printf '%5000s' x >f; { head -n -18446744073709551615; wc -c; } <f",
		"printf 'one\\ntwo\\n' | { head -n -99999999999999999999; wc -c; }",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}

func TestLinuxCacheLegacyLineCounts(t *testing.T) {
	for _, script := range []string{
		"{ tail -0 - b.txt -; cat; } <a.txt",
		"{ tail -1 - -; cat; } <a.txt",
		"tail -1 -- - <a.txt",
		"tail +2 -- - <a.txt",
		"tail +2 -- <a.txt",
		"tail -2l -- a.txt",
		"tail -1 -- a.txt b.txt",
		"tail -1 missing b.txt",
		"tail -n1 missing b.txt",
		"tail +2 -- a.txt b.txt",
		"tail +2 -n1 <a.txt",
		"tail a.txt -1",
		"head -1l a.txt b.txt",
		"head -1 -n2 a.txt",
		"head -n1 -2 a.txt",
		"head a.txt -1",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}

func TestLinuxCacheWCSharedInput(t *testing.T) {
	// With a page-aligned file wc can seek over part of its input. Check
	// the direct byte count and the stream and line-counting paths too.
	for _, script := range []string{
		"{ head -n -1; wc -c; } <block",
		"{ head -n -1; wc -c - -; } <block",
		"{ head -n -1; cat | wc -c; } <block",
		"{ read line; wc -c; } <first",
		"{ read line; wc -mc; } <first",
		"{ read line; LC_ALL=C.UTF-8 wc -mc; } <first",
		"{ read line; wc -lc; } <first",
		"{ read line; wc -c; } <odd",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "block", data: strings.Repeat("x", 16384)},
				{name: "first", data: "a\n" + strings.Repeat("x", 8190)},
				{name: "odd", data: "a\n" + strings.Repeat("x", 8191)},
			}})
		})
	}
}
