package shell

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestSourceRunsFileInCurrentShell(t *testing.T) {
	for _, tc := range []struct {
		name, script, stdout, stderr string
		status                       int
	}{
		{"state persists", `cat >lib.sh <<'EOF'
greeting=hello
greet() { echo "$greeting $1"; }
cd dir
set -u
EOF
. ./lib.sh; greet world; pwd; echo "${unset_variable}"; echo skipped`, "hello world\n/w/dir\n", "unset_variable", 127},
		{"source alias and plain name", `echo 'x=from-plain' >lib.sh; source lib.sh; echo "$x"`, "from-plain\n", "", 0},
		{"status of last command", `printf 'true\nfalse\n' >lib.sh; . ./lib.sh; echo $?`, "1\n", "", 0},
		{"empty file succeeds", `: >lib.sh; false; . ./lib.sh; echo $?`, "0\n", "", 0},
		{"return stops the file", `printf 'echo before\nreturn 7\necho after\n' >lib.sh; . ./lib.sh; echo "status $?"`, "before\nstatus 7\n", "", 0},
		{"return without status", `printf 'false\nreturn\n' >lib.sh; . ./lib.sh; echo "status $?"`, "status 1\n", "", 0},
		{"return in a function returns from the function", `printf 'f() { return 3; }\nf\necho "in file $?"\n' >lib.sh; . ./lib.sh; echo "status $?"`, "in file 3\nstatus 0\n", "", 0},
		{"return in a file sourced from a function", `printf 'return 4\n' >lib.sh; f() { . ./lib.sh; echo "in function $?"; return 5; }; f; echo "status $?"`, "in function 4\nstatus 5\n", "", 0},
		{"return outside function or file", `return 1`, "", "only available in a function or a sourced file", 1},
		{"operands set positional parameters", `printf 'echo "$# $1 $2"\n' >lib.sh; f() { . ./lib.sh one two; echo "$# $1"; . ./lib.sh; }; f outer`, "2 one two\n1 outer\n1 outer \n", "", 0},
		{"no operand keeps caller parameters", `printf 'set --\n' >lib.sh; f() { . ./lib.sh; echo "$#"; }; f a b`, "0\n", "", 0},
		{"nested files", `printf 'echo inner "$1"\nreturn 2\n' >inner.sh; printf '. ./inner.sh deep\necho "outer $? $1"\n' >outer.sh; . ./outer.sh top`, "inner deep\nouter 2 top\n", "", 0},
		{"assignment before dot persists", `: >lib.sh; x=kept . ./lib.sh; echo "$x"`, "kept\n", "", 0},
		{"assignment before source is temporary", `echo 'echo "in $x"' >lib.sh; x=temporary source ./lib.sh; echo "out $x"`, "in temporary\nout \n", "", 0},
		{"file reads redirected input", `echo 'read -r line; echo "got $line"' >lib.sh; . ./lib.sh <a.txt`, "got alpha\n", "", 0},
		{"pipeline stage is isolated", `echo 'x=child' >lib.sh; x=parent; . ./lib.sh | cat; echo "$x"`, "parent\n", "", 0},
		{"errexit applies inside the file", `printf 'false\necho skipped\n' >lib.sh; set -e; . ./lib.sh; echo skipped`, "", "", 1},
		{"errexit is ignored in a condition", `printf 'false\necho reached\n' >lib.sh; set -e; . ./lib.sh || echo failed; echo done`, "reached\ndone\n", "", 0},
		{"missing file stops the script", `. ./missing; echo skipped`, "", ".: ", 1},
		{"missing file in a function stops the script", `f() { . ./missing; echo skipped; }; f; echo skipped`, "", ".: ", 1},
		{"missing file under source continues", `source ./missing; echo "status $?"`, "status 1\n", "source: ", 0},
		{"directory is an error", `source dir; echo "status $?"`, "status 1\n", "source: ", 0},
		{"no operand stops the script", `.; echo skipped`, "", ".: filename argument required", 2},
		{"no operand under source continues", `source; echo "status $?"`, "status 2\n", "source: filename argument required", 0},
		{"syntax error runs none of the file", `printf 'echo partial\nif\n' >lib.sh; source ./lib.sh; echo "status $?"`, "status 2\n", "source: ./lib.sh: ", 0},
		{"pipeline stage failure stays in the stage", `. ./missing | cat; echo "status $?"`, "status 0\n", ".: ", 0},
		{"break reaches the caller's loop", `echo break >lib.sh; for i in 1 2; do . ./lib.sh; echo skipped; done; echo "after $i"`, "after 1\n", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, diagnostic bytes.Buffer
			status, err := New().Run(t.Context(), syntaxWorkspace(t), tc.script, &out, &diagnostic)
			if err != nil || status != tc.status || out.String() != tc.stdout ||
				(tc.stderr == "") != (diagnostic.Len() == 0) || !strings.Contains(diagnostic.String(), tc.stderr) {
				t.Fatalf("status %d, error %v, stdout %q, stderr %q", status, err, out.String(), diagnostic.String())
			}
		})
	}
}

func TestSourceLimits(t *testing.T) {
	for _, tc := range []struct {
		name, script, reason string
		steps                int
	}{
		{"recursion", `echo '. ./self.sh' >self.sh; . ./self.sh || echo escaped`, "nesting", 0},
		{"steps", `printf 'while :; do :; done\n' >loop.sh; . ./loop.sh || echo escaped`, "step", 50},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := New()
			engine.MaxSteps = tc.steps
			var out, diagnostic bytes.Buffer
			status, err := engine.Run(t.Context(), syntaxWorkspace(t), tc.script, &out, &diagnostic)
			if status != 1 || !errors.Is(err, ErrExecutionLimit) || !strings.Contains(err.Error(), tc.reason) || out.Len() != 0 {
				t.Fatalf("status %d, error %v, stdout %q, stderr %q", status, err, out.String(), diagnostic.String())
			}
		})
	}
	// The script size limit applies to the file.
	var out, diagnostic bytes.Buffer
	workspace := syntaxWorkspace(t)
	if err := workspace.WriteFile(t.Context(), "/w/big.sh", bytes.Repeat([]byte("#\n"), maxScriptBytes)); err != nil {
		t.Fatal(err)
	}
	status, err := New().Run(t.Context(), workspace, `source big.sh; echo "status $?"`, &out, &diagnostic)
	if err != nil || status != 0 || out.String() != "status 2\n" || !strings.Contains(diagnostic.String(), "source: big.sh: shell input exceeds") {
		t.Fatalf("status %d, error %v, stdout %q, stderr %q", status, err, out.String(), diagnostic.String())
	}
}
