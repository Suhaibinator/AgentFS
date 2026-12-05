//go:build darwin || linux

package conformance

import "testing"

// sourceFiles are the scripts that the . and source cases read.
var sourceFiles = []extraFile{
	{name: "lib.sh", data: "AFS_GREETING=hello\ngreet() { echo \"$AFS_GREETING $1\"; }\ncd dir\n"},
	{name: "ret.sh", data: "echo before\nreturn 7\necho after\n"},
	{name: "last.sh", data: "true\nfalse\n"},
	{name: "empty.sh"},
	{name: "inner.sh", data: "echo inner\nreturn 3\n"},
	{name: "outer.sh", data: ". ./inner.sh\necho \"outer $?\"\nAFS_NESTED=yes\n"},
	{name: "brk.sh", data: "break\n"},
	{name: "fail.sh", data: "false\necho reached\n"},
	{name: "args.sh", data: "echo \"$# $1 $2\"\n"},
	{name: "dir/rel.sh", data: "echo relative\n"},
}

// TestDotSourcing compares . with the POSIX sh reference: bash in POSIX mode
// on macOS and dash on Linux.
func TestDotSourcing(t *testing.T) {
	for _, tc := range []struct{ name, script string }{
		{"variable function and directory persist", `. ./lib.sh; greet world; echo "$AFS_GREETING"; pwd`},
		{"path with a slash is relative to the directory", `. dir/rel.sh; cd dir && . ./rel.sh`},
		{"return stops the file", `. ./ret.sh; echo "status $?"`},
		{"status of the last command", `. ./last.sh; echo "status $?"`},
		{"empty file succeeds", `false; . ./empty.sh; echo "status $?"`},
		{"nested files", `. ./outer.sh; echo "status $? $AFS_NESTED"`},
		{"return from a function and a file", `f() { . ./ret.sh; echo "in function $?"; return 5; }; f; echo "status $?"`},
		{"assignment before dot persists", `AFS_KEPT=yes . ./empty.sh; echo "$AFS_KEPT"`},
		{"break reaches the caller's loop", `for i in 1 2; do . ./brk.sh; echo skipped; done; echo "after $i"`},
		{"errexit applies inside the file", `set -e; . ./fail.sh; echo skipped`},
		{"dot in a pipeline stage is isolated", `AFS_GREETING=parent; . ./lib.sh | cat; echo "$AFS_GREETING"; pwd`},
		{"redirected input", `printf 'read -r line\necho "got $line"\n' >reader.sh; . ./reader.sh <a.txt`},
	} {
		t.Run(tc.name, func(t *testing.T) { compareFiles(t, tc.script, sourceFiles...) })
	}
	// A file that cannot be read stops the noninteractive shell. bash
	// exits with status 1 and dash with 2.
	for _, script := range []string{`. ./missing; echo skipped`, `f() { . ./missing; echo skipped; }; f; echo skipped`} {
		t.Run(script, func(t *testing.T) { runOracle(t, oracleCase{script: script, files: sourceFiles}) })
	}
	t.Run("definitions persist between calls", func(t *testing.T) {
		runOracle(t, oracleCase{exactStatus: true, files: sourceFiles, calls: []string{`. ./lib.sh`, `greet again; pwd`}})
	})
}

// TestBashSource compares source, which dash lacks, with bash. A file run
// in a condition ignores errexit in bash 5, as in AgentFS, but not in bash 3.2
// or dash, so no case asserts it.
func TestBashSource(t *testing.T) {
	for _, tc := range []struct{ name, script string }{
		{"variable function and directory persist", `source ./lib.sh; greet world; pwd`},
		{"operands are positional parameters for the file", `f() { source ./args.sh one two; echo "$# $1"; source ./args.sh; echo "$# $1"; }; f p q`},
		{"missing file continues", `source ./missing; echo "status $?"`},
		{"missing operand continues", `source; echo "status $?"`},
		{"return stops the file", `source ./ret.sh; echo "status $?"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runOracle(t, oracleCase{script: tc.script, files: sourceFiles, exactStatus: true, bash: true})
		})
	}
}
