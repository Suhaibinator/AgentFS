package conformance

import (
	"strings"
	"testing"
)

func TestLinuxCacheGrepBuffer(t *testing.T) {
	// -m1 permits an explicit input to be the output file. Match any
	// byte so even a partial line written by the previous file is visible.
	for _, script := range []string{
		"grep -hm1 . short z >z", "grep -hm1 . exact z >z",
		"grep -hm1 . long z >z", "grep -hm1 . twice z >z",
		"grep -hm1 . exact - <z >z", "grep -hm1 . first rest z >z",
		"grep -hm1 . first exact z >z", "grep -hm1 . exact exact z >z",
		"grep -hom1 '.*' exact z >z", "grep -hom1 '.*' twice z >z",
		"grep -m1 . a z >z", "grep -m1 . b z >z", "grep -hnm1 . a z >z",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "short", data: strings.Repeat("s", 4094) + "\n"},
				{name: "exact", data: strings.Repeat("e", 4095) + "\n"},
				{name: "long", data: strings.Repeat("l", 4096) + "\n"},
				{name: "twice", data: strings.Repeat("t", 8191) + "\n"},
				{name: "first", data: "1\n"}, {name: "rest", data: strings.Repeat("r", 4093) + "\n"},
				{name: "a", data: strings.Repeat("a", 4093) + "\n"},
				{name: "b", data: strings.Repeat("b", 8189) + "\n"},
				{name: "z", data: ""},
			}})
		})
	}
}

func TestLinuxCacheGrepSharedContext(t *testing.T) {
	// GNU grep permits its output as an operand with -m1. Complete
	// blocks from the match can be read back as trailing context.
	for _, script := range []string{
		"grep -hm1 -A1 'x*' q a z >z",
		"grep -hm1 -A1 'x*' f missing a z >z",
		"grep -hm1 -A2 . q z >z",
		"grep -hm1 -A2 . q - <z >z",
		"grep -hm1 -A3 . q >>q",
		"grep -hm1 -A3 . twice >>twice",
		"grep -hm1 -A1 . long >>long",
		"grep -hm1 -A1 . partial >>partial",
		"grep -hm1 -A2 . first >>first",
		"{ head -n1 >/dev/null; grep -hm1 -A1 .; wc -c >&2; } <first >>first",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "q", data: strings.Repeat("x", 4095) + "\n"},
				{name: "a", data: strings.Repeat("x", 4091) + "\n"},
				{name: "f", data: "x\n"}, {name: "z", data: ""},
				{name: "twice", data: strings.Repeat("x", 8191) + "\n"},
				{name: "long", data: strings.Repeat("x", 4096) + "\n"},
				{name: "partial", data: strings.Repeat("x", 4096)},
				{name: "first", data: "start\n" + strings.Repeat("x", 4095) + "\n"},
			}})
		})
	}
}

func TestLinuxCacheRipgrepSharedContext(t *testing.T) {
	// Named inputs keep their original extent. Stdin can read newly
	// appended blocks while looking for lines after the final match.
	for _, script := range []string{
		"rg --sort path -Iom1 -A1 '.*' a - <z >>z; wc -c <z",
		"rg --sort path -Iom1 -A1 '.*' a z >>z; wc -c <z",
		"{ rg --sort path -Iom1 -A2 '.*' a - >>z; wc -c; } <z",
		"{ rg --sort path -Iom1 -A2 '.*' short - >>z; wc -c; } <z",
		"printf x >z; rg --sort path -Inom1 -A2 '.*' short - <z >>z",
		"printf 'x\\ny' >z; rg --sort path -Iom1 -A1 '.*' a - <z >>z",
		"printf 'x\\ny\\n' >z; { rg --sort path -Im1 -A1 '.*' a - >>z; wc -c; } <z",
		"printf 'first\\nx\\n' >z; { read first; rg --sort path -Iom1 -A1 '.*' a - >>z; wc -c; } <z",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "a", data: strings.Repeat(" ", 8190) + "x\n"},
				{name: "short", data: strings.Repeat(" ", 8188) + "x\n"},
				{name: "z", data: "x\n"},
			}})
		})
	}
}

func TestLinuxCacheRipgrepContextReadAhead(t *testing.T) {
	// In multiline mode an LF line anchor makes ripgrep consume the
	// whole stream, including when only one alternative uses the anchor.
	for _, script := range []string{
		"{ rg -Um1 -A1 '^x'; wc -c; } <lines",
		"{ rg -Um1 -A1 'x$'; wc -c; } <lines",
		"{ rg -Um1 -A1 'x|^qqq'; wc -c; } <lines",
		"{ rg -Uxm1 -A1 x; wc -c; } <lines",
		"{ rg -Um1 -A1 x; wc -c; } <lines",
		"{ rg -Uwm1 -A1 x; wc -c; } <lines",
		"{ rg -Um1 -A1 --null-data '^x'; wc -c; } <records",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "lines", data: "x\ny\n" + strings.Repeat("z", 8192)},
				{name: "records", data: "x\x00y\x00" + strings.Repeat("z", 8192)},
			}})
		})
	}
}

func TestLinuxCacheRipgrepBuffer(t *testing.T) {
	for _, args := range []string{
		"--no-filename short", "--no-filename exact", "--no-filename long",
		"short", "exact", "long", "-n short", "-n long",
		"--no-filename first short", "--no-filename first exact",
	} {
		t.Run(args, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: "rg --sort path -m1 -e . " + args + " z >z", files: []extraFile{
				{name: "short", data: strings.Repeat("s", 8190) + "\n"},
				{name: "exact", data: strings.Repeat("e", 8191) + "\n"},
				{name: "long", data: strings.Repeat("l", 8999) + "\n"},
				{name: "first", data: "1\n"},
			}})
		})
	}
}

func TestLinuxCacheRipgrepMergedBlocks(t *testing.T) {
	// The missing operand makes the pending bytes visible. A generated
	// newline is a separate write, as are the fields before each match.
	for _, args := range []string{
		"a", "--no-filename b", "--no-filename c", "--no-filename d",
		"-n numbered", "-nb sample", "-n --field-match-separator XX sample",
		"--column sample", "--vimgrep sample", "-o --column numbered",
		"-A1 e", "-n -C1 f", "-nb -A1 f",
		"-I -M8161 --max-columns-preview d", "-I -A1 -M8180 --max-columns-preview e",
	} {
		t.Run(args, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: "rg --sort path -e x " + args + " missing 2>&1", files: []extraFile{
				{name: "a", data: strings.Repeat("x", 8190)},
				{name: "b", data: strings.Repeat("x", 8191)},
				{name: "c", data: strings.Repeat("x", 8192)},
				{name: "d", data: strings.Repeat("x", 8191) + "\n"},
				{name: "e", data: "x\n" + strings.Repeat("y", 8186)},
				{name: "f", data: strings.Repeat("x\nhello\n", 2000)},
				{name: "numbered", data: strings.Repeat("ax\n", 2000)},
				{name: "sample", data: strings.Repeat("ax\n", 2000)},
			}})
		})
	}
	// A later operand can read only the bytes written before that newline.
	runOracle(t, oracleCase{linuxMatrix: true, script: "rg --sort path -m1 x a z >z",
		files: []extraFile{{name: "a", data: strings.Repeat("x", 8190)}}})
	// A preview can be read back before its omission notice and newline.
	runOracle(t, oracleCase{linuxMatrix: true, script: "rg --sort path -m1 -M8190 --max-columns-preview -I x a z >z",
		files: []extraFile{{name: "a", data: "x" + strings.Repeat("a", 8190)}}})
}

func TestLinuxCacheGrepBinaryContext(t *testing.T) {
	for _, args := range []string{
		"-A1 foo binary a", "-B1 foo binary binary a", "-C0 foo a binary a",
		"-A1 foo a binary", "-A1 -I foo binary a", "-A1 other binary a",
		"-C1 -v foo binary a", "-A1 --no-group-separator foo binary a",
		"-A1 --group-separator=X foo binary a", "-A1 -o foo binary a",
	} {
		t.Run(args, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: "grep " + args + " >out 2>&1", files: []extraFile{
				{name: "binary", data: "foo\x00bar\n"},
				{name: "a", data: "other\nfoo\nlast\n"},
			}})
		})
	}
}

func TestLinuxCacheGrepOnlyMatchingContext(t *testing.T) {
	for _, script := range []string{
		"grep -o foo a a", "grep -o -A1 foo a a", "grep -o -C1 foo a a",
		"grep -o -B1 foo a", "grep -o -A0 '^' a a", "grep -vo -C1 foo a",
		"grep -o -A4 -m1 foo a", "grep -vo -m1 -A1 -f empty a",
		"grep -von -C1 -e foo -e bar a", "rg --sort path -o -A1 foo a a",
		"rg --sort path -vo -C1 foo a",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "a", data: "other\nfoo bar foo\ngap\ngap\nfoo\nlast\n"},
			}})
		})
	}
}
