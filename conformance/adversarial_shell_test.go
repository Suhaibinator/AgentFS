//go:build darwin || linux

package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/vfs"
)

// Shell syntax and expansion that both /bin/sh dialects (macOS bash-as-sh and
// Debian dash) implement identically, including the exit status. Each case is
// a silent divergence in AgentFS: it either produces different output or
// touches different files instead of failing.
func TestAdversarialShellSyntax(t *testing.T) {
	for _, tc := range []struct{ name, script string }{
		// Positional parameters are empty in a noninteractive sh -c script
		// and $# is 0. AgentFS prints the parameter names literally.
		{"positional_parameters", `echo "1[$1] #[$#] @[$@]"`},
		{"positional_parameter_inside_word", `echo x$1y`},
		{"all_parameters", `echo $* $@ "$*" end`},
		// A leading-dot glob matches the . and .. entries in POSIX sh.
		{"dot_glob_includes_dot_entries", `echo .*`},
		// A file-descriptor number before a redirection operator belongs to
		// the operator, not to the argument list.
		{"stdout_fd_number_redirect", `echo hi 1>out; cat out`},
		{"stdout_fd_number_append", `echo hi 1>>out; echo again 1>>out; cat out`},
		{"stdin_fd_number_redirect", `cat 0<a.txt`},
		// cd records the previous directory in OLDPWD and cd - returns to it,
		// printing the new directory.
		{"cd_sets_oldpwd", `cd dir; echo "[$OLDPWD]"`},
		{"cd_dash_returns", `cd dir && cd - && pwd`},
		{"cd_dash_after_two_moves", `cd dir; cd sub; cd -; pwd`},
		// /dev/null is the conventional sink and empty source. AgentFS
		// reports that /dev does not exist and fails the redirection.
		{"stderr_to_dev_null", `cat missing 2>/dev/null; echo $?`},
		{"stdout_to_dev_null", `echo hi >/dev/null; echo $?`},
		{"stdin_from_dev_null", `cat </dev/null; echo $?`},
		{"read_dev_null_operand", `cat /dev/null; echo $?`},
		{"grep_quiet_to_dev_null", `grep alpha a.txt >/dev/null && echo found`},
		// A brace group runs its list in the current shell. AgentFS runs
		// "{" and "}" as unknown commands and executes the inner commands
		// in the wrong directory, removing ./a.txt instead of dir/a.txt.
		{"brace_group_changes_directory", `{ cd dir; rm a.txt; }; ls`},
		{"brace_group_redirect", `{ echo one; echo two; } > out; cat out`},
		// Tilde expansion uses HOME for an unquoted leading ~ only.
		{"tilde_expansion", `HOME=h; echo ~ ~/x a~ '~' "~"`},
		{"tilde_in_mkdir", `HOME=dir; mkdir ~/made; ls dir`},
		// Special builtins that agents use to stop or configure a script.
		// AgentFS reports "command not found" and keeps running the rest
		// of the script, so the commands after them still take effect.
		{"exit_stops_script", `false || exit 3; rm a.txt`},
		{"exit_status_after_success", `echo before; exit 0; rm a.txt`},
		{"errexit_stops_script", `set -e; false; rm a.txt`},
		{"export_assignment", `export AFS_X=1; echo "[$AFS_X]"`},
	} {
		t.Run(tc.name, func(t *testing.T) { compareStatus(t, tc.script) })
	}
}

// Regression guards that currently pass on both platforms.
func TestAdversarialShellGuards(t *testing.T) {
	for _, script := range []string{
		`nosuchcmd; echo $?`,
		`nosuchcmd 2>err || echo fallback; rm err`,
		`echo a\'b "c'd" 'e"f'`,
		`echo 'it'\''s'`,
		`X=1; X=$X$X; echo $X`,
		`ls > out; cat out`,
		`< a.txt`,
		`echo x 2>err >out; cat out err`,
		"cat <<EOF\n$X ${X} \\$X\nEOF",
		"cat <<A; cat <<B\na\nA\nb\nB",
		`true | false | true; echo $?`,
		`echo [!.]*`,
		`echo *[ [ \*`,
		`echo ../work/*.txt`,
		`echo b*/e*`,
		`X='a  b'; echo "[$X]" [$X]`,
		`cat - a.txt - < b.txt`,
		`echo "$" $ "x$"`,
		`false; echo $? $?`,
		`cd dir/../dir/sub/.. && pwd`,
	} {
		t.Run(script, func(t *testing.T) { compareStatus(t, script) })
	}
}

// echo -e is not POSIX. Debian dash and macOS sh print "-e" and interpret the
// escape anyway, while bash interprets the escape without printing "-e".
// AgentFS does neither: it prints a literal backslash-t. Accept either shell's
// result or a loud failure.
func TestAdversarialEchoEscapeOption(t *testing.T) {
	ctx := context.Background()
	fsys, _ := virtualFixture(t, ctx, false, false)
	var stdout, stderr bytes.Buffer
	status, err := shell.New().Run(ctx, fsys, `echo -e 'a\tb|'`, &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	out := stdout.String()
	if status != 0 && stderr.Len() > 0 && out == "" {
		return
	}
	if out != "a\tb|\n" && out != "-e a\tb|\n" {
		t.Fatalf("echo -e printed %q (status %d, stderr %q); want bash %q, sh %q, or a diagnostic", out, status, stderr.String(), "a\tb|\n", "-e a\tb|\n")
	}
}

// $$ is the shell's process ID. A session shell may choose any stable number,
// or reject the expansion, but must not print the two dollar signs.
func TestAdversarialProcessIDParameter(t *testing.T) {
	ctx := context.Background()
	fsys, _ := virtualFixture(t, ctx, false, false)
	var stdout, stderr bytes.Buffer
	status, err := shell.New().Run(ctx, fsys, `echo tmp.$$`, &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if status == 0 && strings.Contains(stdout.String(), "$") {
		t.Fatalf("echo tmp.$$ printed %q; want an expanded number or a diagnostic", stdout.String())
	}
}

// The session persists the working directory between exec calls, so it must
// also persist OLDPWD: cd - in a later call returns to the earlier directory.
func TestAdversarialOldPWDAcrossCalls(t *testing.T) {
	for _, mounted := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		fsys, providers := virtualFixture(t, ctx, mounted, false)
		var stdout, stderr bytes.Buffer
		if status, err := shell.New().Run(ctx, fsys, "cd dir/sub", &stdout, &stderr); err != nil || status != 0 {
			t.Fatalf("mounted=%v first call: status %d err %v stderr %q", mounted, status, err, stderr.String())
		}
		fsys.State.Prune()
		encoded, err := json.Marshal(fsys.State)
		if err != nil {
			t.Fatal(err)
		}
		var restored vfs.State
		if err := json.Unmarshal(encoded, &restored); err != nil {
			t.Fatal(err)
		}
		reopened, err := vfs.Open(&restored, providers)
		if err != nil {
			t.Fatal(err)
		}
		stdout.Reset()
		stderr.Reset()
		status, err := shell.New().Run(ctx, reopened, `cd - && echo "$OLDPWD"`, &stdout, &stderr)
		if err != nil || status != 0 || stdout.String() != "/work\n/work/dir/sub\n" || reopened.State.Cwd != "/work" {
			t.Errorf("mounted=%v second call: status %d err %v stdout %q stderr %q cwd %q; want stdout %q and cwd /work", mounted, status, err, stdout.String(), stderr.String(), reopened.State.Cwd, "/work\n/work/dir/sub\n")
		}
	}
}
