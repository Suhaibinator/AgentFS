//go:build darwin || linux

package conformance

import (
	"runtime"
	"testing"
)

// tree rejects a level of 0, and reports an operand that is not a directory
// on stdout with "[error opening dir]", exiting 2 when it does not exist.
// AgentFS lists a level-0 tree, prints a file operand as a bare name, and
// reports a missing operand on stderr with status 1.
func TestAdversarialTreeOperands(t *testing.T) {
	for _, args := range []string{
		"-L 0 dir; echo $?",
		"a.txt; echo $?",
		"missing; echo $?",
	} {
		t.Run(args, func(t *testing.T) {
			knownGap(t)
			runOracle(t, oracleCase{script: "tree " + args, reference: "tree --noreport --charset UTF-8 -n -N " + args, exactStatus: true})
		})
	}
}

// ripgrep gives a .rgignore rule precedence over a .ignore rule wherever
// either file sits, so a .ignore whitelist in a subdirectory cannot undo a
// .rgignore exclusion from the root. When filters leave nothing to search,
// rg warns on stderr. AgentFS applies the deepest rule and stays silent.
func TestAdversarialRipgrepIgnoreRound3(t *testing.T) {
	for _, c := range []struct {
		script string
		files  []extraFile
	}{
		{`rg -l alpha | sort`, []extraFile{{name: ".rgignore", data: "*.log\n"}, {name: "dir/.ignore", data: "!keep.log\n"}, {name: "dir/keep.log", data: "alpha\n"}}},
		{`rg -l alpha; echo $?`, []extraFile{{name: ".ignore", data: "**\n"}}},
		{`cd dir && rg -l alpha; echo $?`, []extraFile{{name: ".ignore", data: "dir/a.txt\n"}, {name: "dir/.ignore", data: "a.txt\n"}}},
	} {
		t.Run(c.script, func(t *testing.T) {
			knownGap(t)
			runOracle(t, oracleCase{script: c.script, files: c.files, exactStatus: true, scratchOnly: true})
		})
	}
}

// git add expands a glob pathspec against the work tree, matching across
// directories because "*" in a pathspec matches "/". AgentFS treats the
// pathspec as a literal path.
func TestAdversarialGitAddGlobPathspec(t *testing.T) {
	t.Run("star", func(t *testing.T) {
		knownGap(t)
		g := newGitOracle(t)
		g.write("x.txt", "x\n", 0o644)
		g.write("group/y.txt", "y\n", 0o644)
		g.compareExit("add", "add", "*.txt")
		g.compare("status", gitExact, "status", "--short")
	})
	t.Run("question", func(t *testing.T) {
		knownGap(t)
		g := newGitOracle(t)
		g.write("group/item", "changed\n", 0o644)
		g.compareExit("add", "add", "group/ite?")
		g.compare("status", gitExact, "status", "--short")
	})
}

// GNU behavior where BSD differs, gated to Linux: ls exits 2 for a missing
// operand and lets the last of -a and -A win; sed exits 2 for an unreadable
// input and 4 for a directory or an in-place edit of a non-regular file; wc
// still prints a zero count line for a directory operand. The remaining
// cases are passing guards for GNU choices: uniq -du prints nothing, uniq
// terminates an unterminated last line, cat -n numbers across operands, and
// head -n 0 is valid, and wc -cm prints both counts.
func TestAdversarialGNUToolStatus(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("GNU coreutils and sed exit statuses")
	}
	for _, script := range []string{
		`ls missing; echo $?`,
		`ls -aA dir`,
		`sed 's/a/b/' missing a.txt; echo $?`,
		`sed 's/a/b/' dir; echo $?`,
		`sed -n 1p dir a.txt; echo $?`,
		`sed -i p /dev/null; echo $?`,
		`wc -l dir; echo $?`,
		`wc -cm a.txt`,
		`sort a.txt | uniq -du; echo $?`,
		`uniq b.txt`,
		`cat -n a.txt b.txt`,
		`cat -n b.txt b.txt`,
		`head -n 0 a.txt; echo $?`,
	} {
		t.Run(script, func(t *testing.T) { knownGap(t); compareStatus(t, script) })
	}
}

// Guards for find, wc, uniq, sort, cat, head, and tail flag combinations,
// and for grep and rg output options, that agree on both platforms.
func TestAdversarialToolGuardsRound3(t *testing.T) {
	for _, script := range []string{
		`find . -name '*.txt' | sort`,
		`find . -type d | sort`,
		`find . -type f -name 'a*' | sort`,
		`find dir -mindepth 1 | sort`,
		`find . -maxdepth 1 -type d | sort`,
		`find . -mindepth 2 -maxdepth 2 | sort`,
		`find dir/a.txt`,
		`find dir/a.txt -type d; echo $?`,
		`find missing; echo $?`,
		`find . -name 'two*'`,
		`find . -name '.*' | sort`,
		`find . -name '[ab].txt' | sort`,
		`find dir dir/sub | sort`,
		`find . -maxdepth 0`,
		`find emptydir`,
		`find . -name A.TXT; echo $?`,
		`find . -type f -print | wc -l | sed 's/ //g'`,
		`wc -l a.txt b.txt | sed 's/^ *//; s/  */ /g'`,
		`wc -w a.txt | sed 's/^ *//'`,
		`wc -c b.txt | sed 's/^ *//'`,
		`wc -lw a.txt | sed 's/^ *//; s/  */ /g'`,
		`wc -wl a.txt | sed 's/^ *//; s/  */ /g'`,
		`wc -lc empty | sed 's/^ *//; s/  */ /g'`,
		`wc -l < b.txt | sed 's/ //g'`,
		`cat a.txt | wc -w | sed 's/ //g'`,
		`wc -l missing a.txt | sed 's/^ *//; s/  */ /g'; echo $?`,
		`uniq -c a.txt | sed 's/^ *//'`,
		`sort a.txt | uniq -c | sed 's/^ *//'`,
		`sort a.txt | uniq -d`,
		`sort a.txt | uniq -u`,
		`sort a.txt | uniq -cd | sed 's/^ *//'`,
		`uniq empty`,
		`sort -r a.txt`,
		`sort -u a.txt`,
		`sort -ru a.txt`,
		`sort -n a.txt b.txt`,
		`sort b.txt a.txt`,
		`sort -nr dir/a.txt a.txt`,
		`sort empty`,
		`sort missing; echo $?`,
		`cat -n empty`,
		`cat - a.txt < b.txt`,
		`cat a.txt - < b.txt`,
		`cat missing a.txt; echo $?`,
		`head -n 2 a.txt b.txt`,
		`tail -n 1 b.txt`,
		`tail -n 0 a.txt; echo $?`,
		`tail -n 5 a.txt`,
		`tail -n 1 a.txt b.txt`,
		`grep -c alpha a.txt b.txt`,
		`grep -cv alpha a.txt b.txt`,
		`grep -lv alpha a.txt b.txt`,
		`grep -n -c alpha a.txt`,
		`grep -c -q alpha a.txt; echo $?`,
		`grep -h alpha a.txt b.txt dir/a.txt`,
		`cat a.txt | grep -H alpha`,
		`cat a.txt | grep -c alpha - b.txt`,
		`grep -iv ALPHA a.txt`,
		`grep -Fx alpha a.txt`,
		`grep -Fw alph a.txt; echo $?`,
		`grep -nE '^(a|b)' a.txt b.txt`,
		`grep -e alpha -e beta -c a.txt`,
		`grep -ealpha a.txt`,
		`grep -- -x a.txt; echo $?`,
		`grep -e -x a.txt; echo $?`,
		`grep -n '' b.txt`,
		`grep -c '$' b.txt`,
		`grep alpha missing a.txt; echo $?`,
		`grep -l alpha missing a.txt; echo $?`,
		`grep alpha dir a.txt; echo $?`,
		`grep -rc alpha dir | sort`,
		`grep -rl alpha dir a.txt | sort`,
		`rg -c alpha a.txt b.txt`,
		`rg -c alpha b.txt; echo $?`,
		`rg -l -v alpha a.txt b.txt | sort`,
		`rg -n alpha a.txt`,
		`cat a.txt | rg -H alpha`,
		`cat a.txt | rg -n alpha`,
		`rg -x alpha a.txt`,
		`rg -i -s ALPHA a.txt; echo $?`,
		`rg -s -i ALPHA a.txt; echo $?`,
		`rg alpha missing a.txt; echo $?`,
		`rg -n '' b.txt`,
		`rg '\Qa.b\E' a.txt; echo $?`,
		`rg 'a\x{6C}pha' a.txt`,
		`rg '(?P<n>al)pha' a.txt`,
		`rg '\pL+' b.txt`,
	} {
		t.Run(script, func(t *testing.T) { compareStatus(t, script) })
	}
}

var sortFiles = []extraFile{
	{name: "n.txt", data: "10\n9\n-1\n 2\n1.5\nx\n01\n1\n\n-0\n+3\n1e2\n0x10\n 2\n"},
	{name: "m.txt", data: "b 2\na 10\nB 1\na 2\n\tc\n"},
	{name: "dup.txt", data: "a\na\nA\nb\n\nb\n\n\nc\n"},
}

// Guards for sort, uniq, wc, cat, and find option combinations and operand
// errors, from the round-3 sweep. find output is sorted because native
// traversal follows directory order.
func TestAdversarialToolCombinationGuards(t *testing.T) {
	for _, script := range []string{
		`sort -n n.txt`,
		`sort -nr n.txt`,
		`sort -nu n.txt`,
		`sort -u n.txt`,
		`sort m.txt`,
		`sort -r m.txt`,
		`sort -u m.txt dup.txt`,
		`sort -n m.txt`,
		`sort dup.txt`,
		`sort -u dup.txt`,
		`sort -ru dup.txt`,
		`sort -n -r -u n.txt`,
		`sort -run n.txt`,
		`sort - < dup.txt`,
		`sort -n empty; echo $?`,
		`uniq dup.txt`,
		`uniq -u dup.txt`,
		`uniq -d dup.txt`,
		`uniq - < dup.txt`,
		`uniq -- dup.txt`,
		`uniq missing; echo $?`,
		`uniq -c dup.txt | sed 's/^ *//'`,
		`wc -c dup.txt | sed 's/^ *//'`,
		`wc dup.txt n.txt | sed 's/^ *//; s/  */ /g'`,
		`wc -w m.txt n.txt | sed 's/^ *//; s/  */ /g'`,
		`cat dup.txt n.txt | wc -l | sed 's/ //g'`,
		`cat -n dup.txt`,
		`cat -n - < dup.txt`,
		`cat -n -- dup.txt`,
		`cat -- -n; echo $?`,
		`cat dir; echo $?`,
		`cat a.txt dir; echo $?`,
		`find . -maxdepth 1 -mindepth 1 -type l | sort`,
		`find dir/ -maxdepth 1 | sort`,
		`find ./dir -maxdepth 1 | sort`,
		`find dir/../dir -maxdepth 1 | sort`,
		`find . -name 'dir/a.txt'; echo $?`,
		`find . -name '[!a-c]*' -type f | sort`,
		`find . -name '\*'; echo $?`,
		`find . -name '*.TXT'; echo $?`,
		`find . -name 'a*' -name '*t' | sort`,
		`find . -type f -type d; echo $?`,
		`find . -maxdepth 1 -maxdepth 2 -type f | sort`,
		`find . -mindepth 1 -maxdepth 1 -name '.*'`,
		`find .hidden`,
		`find a.txt -maxdepth 0`,
		`find a.txt -mindepth 1; echo $?`,
		`find . -name two\ words -type f`,
		`cd dir && find .. -maxdepth 1 -name 'a*'`,
		`cd dir && find . | sort`,
		`find . -mindepth 5; echo $?`,
		`find . -maxdepth x; echo $?`,
		`find . -type x; echo $?`,
		`find . -name; echo $?`,
	} {
		t.Run(script, func(t *testing.T) { runOracle(t, oracleCase{script: script, files: sortFiles, exactStatus: true}) })
	}
}
