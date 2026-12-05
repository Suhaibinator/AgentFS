//go:build darwin || linux

package conformance

import (
	"bytes"
	"context"
	"runtime"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/shell"
)

// set -e is ignored inside an and-or list except for its last command. A
// brace group whose status comes from such an ignored failure does not stop
// the shell either: POSIX applies errexit to the failed simple command, and
// both dash and bash-as-sh continue after the group. AgentFS exits.
func TestAdversarialErrexitGroups(t *testing.T) {
	for _, script := range []string{
		`set -e; { false && true; }; echo after`,
		`set -e; { { false && true; }; }; echo after`,
		`set -e; { false && true; } > out; echo after; cat out`,
		`set -e; true && { false && true; }; echo after`,
		`set -e; { false && true; echo in; false && true; }; echo after`,
		`set -e; { false && true; }; echo after; false; echo not reached`,
	} {
		t.Run(script, func(t *testing.T) { knownGap(t); compareStatus(t, script) })
	}
}

// Guards for errexit, nounset and pipefail that already agree on both
// platforms.
func TestAdversarialErrexitGuardsRound3(t *testing.T) {
	for _, script := range []string{
		`set -e; { false; echo in; }; echo after`,
		`set -e; { false; echo in; } && echo and; echo after`,
		`set -e; { false; echo in; } || echo or; echo after`,
		`set -e; false && echo x; echo after`,
		`set -e; false || false; echo after`,
		`set -e; { true; false; } | cat; echo after $?`,
		`set -e; echo a | { false; echo in; }; echo after`,
		`set -e -o pipefail; false | true; echo after`,
		`set -o pipefail; false | true; echo $?`,
		`set -o pipefail; exit 3 | true; echo $?`,
		`set -o pipefail; { exit 4; } | true; echo $?`,
		`exit 5 | true; echo $?`,
		`{ exit 6; }; echo not reached`,
		`{ echo a; exit 7; echo b; } > out; echo not reached`,
		`{ echo a; exit 7; } | cat; echo $?`,
		`set -e; { false || false; }; echo after`,
		`set -e; { true && false; }; echo after`,
		`set -e; { false; } || true; echo after`,
		`set -e; { false && true; } | cat; echo after`,
		`set -e; false && true | cat; echo after`,
		`set -e; { true; false && true; } && echo yes; echo after`,
		`set -e; X=1 false; echo after`,
		`set -e; false | false; echo after`,
		`set -e; set -o pipefail; true | false; echo after`,
		`set -e -o pipefail; false | true || echo caught; echo after`,
		`set -o pipefail; false | true && echo yes || echo no`,
		`set -o pipefail; exit 3 | exit 4 | true; echo $?`,
		`set -o pipefail; set +o pipefail; false | true; echo $?`,
		`set -o pipefail | true; false | true; echo $?`,
		`set -e | true; false; echo after`,
		`set -eo pipefail; echo ok`,
		`set -e; cat missing || true; echo after`,
		`set -e; grep -q nomatch a.txt && echo found; echo after`,
		`set -e; set +e; false; echo after`,
		`set -u; X=1 echo hi; echo after`,
		`set -u; echo $# $? $$ >/dev/null; echo ok`,
		`set -u; echo "$@" ok`,
		`false; { exit; }; echo not reached`,
		`{ exit 3; } && echo yes; echo not reached`,
	} {
		t.Run(script, func(t *testing.T) { compareStatus(t, script) })
	}
}

// AgentFS follows bash's echo, not the XSI echo of macOS /bin/sh: without
// -e, backslashes are printed as written, \c is ordinary text, and -E is an
// option. These run the reference under bash.
func TestAdversarialBashEcho(t *testing.T) {
	for _, script := range []string{
		`echo 'a\tb'`,
		`echo "first\nsecond"`,
		`echo 'x\c'; echo y`,
		`echo 'a\\b'`,
		`echo '\0101'`,
		`echo -E 'a\tb'`,
		`echo -e 'a\tb' -E`,
		`echo -en 'a\nb'`,
		`echo -- -n`,
		`echo -nE 'a\tb'`,
		`echo -ne`,
		`echo -x a`,
		`echo -`,
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{script: script, exactStatus: true, bash: true})
		})
	}
}

// cd without an operand goes to HOME. When HOME is not set, bash reports
// "HOME not set", fails with status 1, and stays in the current directory.
// The fixture session has no HOME, as a fresh AgentFS session does not.
func TestAdversarialCdWithoutHome(t *testing.T) {
	knownGap(t)
	for _, mounted := range []bool{false, true} {
		ctx := context.Background()
		fsys, _ := virtualFixture(t, ctx, mounted, false)
		if _, ok := fsys.State.Env["HOME"]; ok {
			t.Fatal("fixture unexpectedly sets HOME")
		}
		var stdout, stderr bytes.Buffer
		status, err := shell.New().Run(ctx, fsys, `cd dir; cd; echo $?; pwd`, &stdout, &stderr)
		if err != nil {
			t.Fatal(err)
		}
		if stdout.String() != "1\n/work/dir\n" || fsys.State.Cwd != "/work/dir" || !strings.Contains(stderr.String(), "HOME not set") {
			t.Errorf("mounted=%v: cd without HOME printed %q and %q to stderr, leaving cwd %q (status %d); want status 1, \"HOME not set\", and the directory unchanged at /work/dir", mounted, stdout.String(), stderr.String(), fsys.State.Cwd, status)
		}
	}
}

// Shell guards from the round-3 audit: brace groups, descriptor order,
// /dev/null, tilde, IFS, and positional parameters.
func TestAdversarialShellGuardsRound3(t *testing.T) {
	for _, script := range []string{
		`{ echo a; echo b; } | sort -r`,
		`{ echo b; echo a; } | { sort; echo end; }`,
		`{ { echo a; }; }`,
		"{\necho a\necho b\n}",
		"{ echo a\n} > out; cat out",
		`{ echo a; } 2>&1 > out; cat out`,
		`{ echo err >&2; } 2>&1 > out | cat; cat out`,
		`{ echo err >&2; } > out 2>&1; cat out`,
		`echo x 2>&1 >out | cat; cat out`,
		`echo hi >&2 2>/dev/null`,
		`echo hi 2>/dev/null >&2`,
		`echo hi 1>&2 | cat`,
		`echo }`,
		`echo { }`,
		`echo a }`,
		`{ echo }; }`,
		`{ echo a; }; { echo b; }`,
		`{ echo a; } && { echo b; }`,
		`{ echo a; } | { cat; }`,
		`{ cd dir; } ; pwd`,
		`{ cd dir; } | cat; pwd`,
		`cd dir | cat; pwd`,
		`X=1 | cat; echo "[$X]"`,
		`export Y=2 | cat; echo "[$Y]"`,
		`{ X=5; }; echo $X`,
		`X=a; { X=b; } > out; echo $X`,
		`HOME=h; echo ~/a:~/b`,
		`HOME=h; X=~/a:~/b; echo $X`,
		`HOME=h; X=a:~/b; echo $X`,
		`HOME=h; echo x=~/a`,
		`HOME=h; echo "~"/x ~'/x'`,
		`HOME=h; echo \~/x`,
		`IFS=:; X=a:b:c; echo $X`,
		`IFS=:; X=a::b; echo $X`,
		`IFS=:; X=:a:; echo [$X]`,
		`IFS=' :'; X=' a : b '; echo [$X]`,
		`IFS=; X='a b'; echo [$X]`,
		`IFS=,; echo a,b`,
		`X='a.txt b.txt'; cat $X`,
		`X='*.txt'; echo $X "$X"`,
		`X='dir/*'; echo $X`,
		`X='[ab].txt'; echo $X`,
		`X=' '; echo [$X]`,
		`X=; echo [$X] ["$X"]`,
		`echo x"$@"y`,
		`echo "x$@y"`,
		`echo ${#}`,
		`echo $10 ${10}`,
		`echo $@x`,
		`false; X=$?; echo $X`,
		`false; echo ${?}`,
		`echo a > out > out2; cat out out2`,
		`echo a > out 2> out; cat out`,
		`echo a >> out; echo b > out; cat out`,
		`> out; ls out`,
		`>> out; ls out`,
		`2> out; ls out`,
		`< a.txt cat`,
		`> out echo hi; cat out`,
		`echo hi 1> out 1>&2`,
		`echo hi 2>&1 1>&2`,
		`cat a.txt 2>&1 1>/dev/null`,
		`echo x 1>&1`,
		`echo x 2>&2`,
		`cat 0<a.txt 0<b.txt`,
		`cat < a.txt < b.txt`,
		`X=out; echo hi > $X; cat out`,
		`X='o u'; echo hi > "$X"; cat "o u"`,
		`HOME=dir; echo hi > ~/f; cat dir/f`,
		`echo 2>&1 x`,
		`echo a 2>/dev/null b`,
		`echo a 1 >out; cat out`,
		"cat <<'E O'\nx\nE O\n",
		"cat <<\"EOF\"\n$X\nEOF\n",
		"cat <<E\\OF\n$X\nEOF\n",
		"cat <<EOF | sort\nb\na\nEOF\n",
		"cat <<EOF > out; cat out\nhi\nEOF\n",
		"{ cat <<EOF; }\ninside\nEOF\n",
		"cat <<EOF && echo after\nbody\nEOF\n",
		"cat <<EOF\n\\$X \\\\ \\a \"q\" 'q'\nEOF\n",
		"X=1; cat <<EOF\n${X}x $X$X\nEOF\n",
		"cat <<EOF\nEOF\n",
		"cat <<EOF\n  EOF\nEOF\n",
		"cat <<-EOF\n\t\tx\n\tEOF\n",
		"cat <<EOF\nline\\\ncontinued\nEOF\n",
		"cat <<'EOF'\nline\\\nkept\nEOF\n",
		"cat < a.txt <<EOF\nheredoc\nEOF\n",
		"cat <<EOF < a.txt\nheredoc\nEOF\n",
		`cat /dev/null a.txt`,
		`grep alpha /dev/null a.txt`,
		`grep -c alpha /dev/null; echo $?`,
		`grep -l alpha /dev/null a.txt`,
		`sed p /dev/null`,
		`sed -n p /dev/null a.txt`,
		`head /dev/null; echo $?`,
		`tail /dev/null; echo $?`,
		`head -n 1 /dev/null a.txt`,
		`sort /dev/null a.txt`,
		`uniq /dev/null`,
		`ls /dev/null`,
		`ls -d /dev/null`,
		`find /dev/null -name null`,
		`find /dev/null -type f; echo $?`,
		`rm /dev/null; echo $?`,
		`mv a.txt /dev/null; echo $?`,
		`mkdir /dev/null; echo $?`,
		`mkdir -p /dev/null; echo $?`,
		`cat a.txt > /dev/null 2>&1; echo $?`,
		`echo x >> /dev/null; echo $?`,
		`echo x 2>> /dev/null; echo $?`,
		`rg alpha /dev/null; echo $?`,
		`rg alpha a.txt /dev/null; echo $?`,
	} {
		t.Run(script, func(t *testing.T) { compareStatus(t, script) })
	}
}

// State carries over between exec calls through a JSON round trip: the
// working directory, OLDPWD, variables, and overlay edits, including
// deletions and recreated paths in a mounted repository.
func TestAdversarialSessionSequences(t *testing.T) {
	for _, calls := range [][]string{
		{"cd dir", "pwd"},
		{"cd dir", "cd sub", "cd -", "echo $OLDPWD"},
		{"X=1", "echo $X"},
		{"X='a b'", `echo "$X" $X`},
		{"export Y=2", "echo $Y"},
		{"mkdir n", "ls -d n"},
		{"mkdir -p n/m", "rm -r n/m", "ls n"},
		{"rm a.txt", "ls", "echo x > a.txt", "cat a.txt"},
		{"rm -r dir", "mkdir dir", "ls dir"},
		{"mv dir d2", "ls d2", "mv d2 dir", "ls dir"},
		{"cd dir", "rm a.txt", "ls", "cd ..", "ls dir"},
		{"echo hi > emptydir/f", "rm emptydir/f", "ls emptydir"},
		{"cp -r dir d3", "rm -r dir", "ls d3"},
		{"cd emptydir", "cd ../dir/sub", "cd -", "pwd"},
		{"cd dir", "cd ..", "rm -r dir", "cd -", "pwd"},
		{"mkdir x", "cd x", "cd ..", "rm -r x", "cd -", "pwd"},
		{"rm bin/exe", "ls bin", "rm -r bin", "ls"},
		{"HOME=dir", "mkdir ~/h", "ls dir"},
		{"cd dir", "mv ../a.txt ../c.txt", "ls .."},
		{"echo a > f", "echo b >> f", "cat f"},
		{"cp a.txt dir/", "rm a.txt", "cat dir/a.txt", "ls"},
		{"mkdir -p x/y", "cd x/y", "cd ../..", "rm -r x", "ls"},
		{"cd emptydir", "echo x > f", "cd ..", "rm -r emptydir", "mkdir emptydir", "ls emptydir"},
		{"X=dir", "cd $X", "pwd"},
		{"rm -r dir/sub", "mkdir dir/sub", "echo s > dir/sub/f", "find dir | sort"},
		{"mv a.txt dir/sub/", "ls dir/sub", "mv dir/sub/a.txt .", "cat a.txt"},
		{"cp -r dir newdir", "rm newdir/a.txt", "ls dir newdir"},
		{"cd dir/sub", "cd ../..", "echo $OLDPWD"},
		{"cd dir", "cd -", "cd -", "pwd"},
		{"rm -r bin", "mkdir bin", "echo y > bin/exe", "ls -l bin | sed 's/[ @].*//'"},
		{"mv dir/a.txt a.txt", "cat a.txt", "ls dir"},
		{"rm empty", "echo > empty", "wc -c empty | sed 's/ *//'"},
		{"mkdir n", "mv n emptydir/", "ls emptydir", "rm -r emptydir/n", "ls emptydir"},
		{"X=1", "X=$X$X", "echo $X"},
		{"cd dir", "X=$PWD", "cd ..", "echo $X"},
		{"export P=a", "P=b", "echo $P"},
	} {
		t.Run(strings.Join(calls, "; "), func(t *testing.T) {
			runOracle(t, oracleCase{calls: calls, exactStatus: true})
		})
	}
}

// bash reports an unset parameter under set -u as "unbound variable" and
// exits with status 127 (bash 3.2 and 5 agree). AgentFS exits 2, as dash
// does.
func TestAdversarialBashNounsetStatus(t *testing.T) {
	for _, script := range []string{
		`set -u; echo $NOPE; echo after`,
		`set -o nounset; echo ${NOPE}x; echo after`,
		`set -u; { echo "$NOPE"; }; echo after`,
	} {
		t.Run(script, func(t *testing.T) {
			knownGap(t)
			runOracle(t, oracleCase{script: script, exactStatus: true, bash: true})
		})
	}
}

// Shell guards checked against bash 5. An empty HOME makes a tilde expand to
// an empty argument, which bash 5 keeps (bash 3.2 drops it).
func TestAdversarialBash5Guards(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("macOS ships bash 3.2")
	}
	for _, script := range []string{
		`HOME=; echo ~ ~/x`,
		`exit abc; echo after`,
		`exit 1 2; echo after`,
		`< missing; echo $?`,
		`cd missing; echo $?`,
		`set -e; cd missing; echo after`,
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{script: script, exactStatus: true, bash: true})
		})
	}
}

// bash accepts echo options as separate words and applies the last of -e and
// -E. AgentFS rejects options after the first word as ambiguous.
func TestAdversarialBashEchoSeparateOptions(t *testing.T) {
	for _, script := range []string{
		`echo -n -e 'a\tb'; echo`,
		`echo -e -n x; echo`,
		`echo -n -n x; echo`,
		`echo -E -e 'a\tb'`,
		`echo -e -E 'a\tb'`,
		`echo -n -E -e 'c\td'; echo`,
	} {
		t.Run(script, func(t *testing.T) {
			knownGap(t)
			runOracle(t, oracleCase{script: script, exactStatus: true, bash: true})
		})
	}
}
