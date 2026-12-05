//go:build darwin || linux

package conformance

import (
	"runtime"
	"strconv"
	"testing"
)

// Guard: outside a Git repository ripgrep does not read .gitignore files, and
// a scratch workspace is not a repository. The mounted variant is a
// repository, where rg does apply them, so these cases skip it.
func TestAdversarialRipgrepGitignoreOutsideRepository(t *testing.T) {
	files := []extraFile{{".gitignore", "a.txt\ndir/\n", 0o644}, {"sub/.gitignore", "*\n", 0o644}, {"sub/alpha", "alpha\n", 0o644}}
	for _, script := range []string{
		`rg -l alpha | sort`,
		`rg -l alpha dir`,
		`cd dir && rg -l alpha`,
		`rg -c alpha sub`,
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{script: script, reference: script, files: files, exactStatus: true, scratchOnly: true})
		})
	}
}

// ripgrep 15 skips any number of UTF-8 byte order marks at the start of an
// ignore file, but not one at the start of a later line. ripgrep 14 keeps
// them in the first pattern; AgentFS follows the current release.
func TestAdversarialRipgrepIgnoreByteOrderMark(t *testing.T) {
	if referenceRGMajor(t) < 15 {
		t.Skip("reference ripgrep predates skipping a byte order mark in ignore files")
	}
	for _, c := range []struct {
		script string
		files  []extraFile
	}{
		{`rg -l alpha | sort`, []extraFile{{name: ".ignore", data: "\ufeff/a.txt\n"}}},
		{`rg -l alpha | sort`, []extraFile{{name: ".rgignore", data: "\ufeff\ufeff/a.txt\n"}}},
		{`rg -l alpha | sort`, []extraFile{{name: ".ignore", data: "x\n\ufeff/a.txt\n"}}},
		{`mkdir .git && rg -l alpha | sort`, []extraFile{{name: ".gitignore", data: "\ufeff\ufeff/a.txt\n"}}},
	} {
		t.Run(c.script+" "+c.files[0].name+" "+strconv.Quote(c.files[0].data), func(t *testing.T) {
			runOracle(t, oracleCase{script: c.script, files: c.files, exactStatus: true, scratchOnly: true})
		})
	}
}

func TestAdversarialSearchRound2(t *testing.T) {
	for _, tc := range []struct{ name, script string }{
		// rg prints paths as they derive from the operand, without cleaning.
		{"rg_keeps_operand_spelling", `rg delta dir//`},
		{"rg_list_keeps_operand_spelling", `rg -l delta dir//`},
		// The obsolescent +N form is a line offset for a single file on both
		// GNU and BSD tail.
		{"tail_plus_offset", `tail +2 a.txt`},
		{"tail_plus_offset_stdin", `tail +3 < a.txt`},
	} {
		t.Run(tc.name, func(t *testing.T) { compareStatus(t, tc.script) })
	}
}

// GNU grep -r without a file operand searches "." and omits the "./" prefix.
// BSD grep keeps it, so this is checked on Linux only.
func TestAdversarialGNUGrepRecursiveDefaultOperand(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("BSD grep prints ./ prefixes")
	}
	for _, script := range []string{
		`grep -r beta | sort`,
		`cd dir && grep -r delta`,
		`grep -rl alpha | sort`,
		`grep -rc delta | sort`,
	} {
		t.Run(script, func(t *testing.T) { compareStatus(t, script) })
	}
}

// Passing guards for round 2 search and text cases.
func TestAdversarialSearchGuardsRound2(t *testing.T) {
	for _, script := range []string{
		`rg -l delta ./dir/../dir`,
		`rg -l delta ./`,
		`echo 'alphabet alpha' | grep -w alpha`,
		`echo 'xalpha alphax' | grep -w alpha; echo $?`,
		`echo 'aa a' | grep -wE 'a+'`,
		`echo 'ab a' | grep -wE 'a|ab'`,
		`echo 'ab' | grep -x 'a\|ab'`,
		`echo ab | grep -E -x 'a|ab'`,
		`echo ab | grep -F -x -e a -e ab`,
		`echo ab | rg -w 'a|ab'`,
		`echo ab | rg -x 'a|ab'`,
		`grep -F -x '' a.txt; echo $?`,
		`grep -q alpha missing a.txt; echo $?`,
		`grep alpha missing a.txt; echo $?`,
		`echo abcd | sed -E 's/a|ab/X/'`,
		`echo baaac | sed 's/a*/X/g'`,
		`echo abc | sed 's/x*/-/g'`,
		`echo xyx | sed -E 's/(x|xy)(z|yx)?/[\1][\2]/'`,
		`echo abab | sed -E 's/(ab)*$/X/'`,
		`sed -n '/alpha/s//A/p' a.txt`,
		`sed 's/beta//; s//X/' a.txt`,
		`sed -E 's/(a)(b)?/[\2]/' a.txt`,
		`sed -n '3,1p' a.txt`,
		`sed -n '/beta/,1p' a.txt`,
		`sed -n '/beta/,/alpha/p' a.txt a.txt`,
		`sed -n '$p' a.txt empty`,
	} {
		t.Run(script, func(t *testing.T) { compareStatus(t, script) })
	}
}
