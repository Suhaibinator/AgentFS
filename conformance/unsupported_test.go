//go:build darwin || linux

package conformance

import (
	"context"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/shell"
)

// These scripts exercise the virtual engine only. Some are valid native shell
// programs, so giving them to the host oracle would run the rejected syntax.
func TestUnsupportedShellCommands(t *testing.T) {
	for _, tc := range []struct {
		name, script, reason, alternative string
	}{
		{"argument expansion", "xargs cat", "xargs", "command not found"},
		{"column processing", "awk '{print $1}' a.txt", "awk", "command not found"},
		{"column selection", "cut -c 1 a.txt", "cut", "command not found"},
		{"file comparison", "diff a.txt b.txt", "diff", "command not found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireShellRejection(t, tc.script, 127, tc.reason, tc.alternative)
		})
	}
}

func TestUnsupportedCompoundSyntax(t *testing.T) {
	for _, tc := range []struct {
		name, script, reason, alternative string
	}{
		{"arithmetic command", "echo prefix >prefix; ((value=1))", "arithmetic", ""},
		{"backticks", "echo prefix >prefix; echo `echo body >body`", "substitution", "pipeline"},
		{"grouping", "echo prefix >prefix; (echo body >body)", "group", "separate"},
		{"process substitution", "echo prefix >prefix; cat <(echo body >body)", "substitution", "pipeline"},
		{"background job", "echo prefix >prefix; echo body >body &", "background", ";"},
		{"unsupported descriptor", "echo prefix >prefix; echo body 3>&1", "redirection", "2>"},
		{"arithmetic for loop", "echo prefix >prefix; for ((i=0;i<2;i++)); do echo body; done", "arithmetic", "variable"},
		{"Bash function keyword", "echo prefix >prefix; function body { echo body; }", "function", "unsupported"},
		{"case fallthrough", "echo prefix >prefix; case word in word) echo body ;& esac", "case", "unsupported"},
		{"arrays in skipped conditional", "echo prefix >prefix; if false; then values=(one two); fi", "array", ""},
		{"unsupported test operator in unused function", "echo prefix >prefix; body() { [[ -o nounset ]]; }", "test operator", ""},
		{"process substitution in short-circuited test", "echo prefix >prefix; [[ word || -n <(echo body) ]]", "substitution", "pipeline"},
		{"array index in skipped parameter expansion", "echo prefix >prefix; true || echo ${value[0]:-fallback}", "array", ""},
		{"process substitution in unselected operand", "echo prefix >prefix; value=present; echo ${value:-$(cat <(echo hidden))}", "substitution", ""},
		{"process substitution in unused function", "echo prefix >prefix; body() { cat <(echo body); }", "substitution", "pipeline"},
		{"background job in skipped substitution", "echo prefix >prefix; true || echo $(echo $(echo body >&2 &))", "background", ";"},
		{"backticks in substitution in skipped heredoc", "echo prefix >prefix; false && cat <<END\n$(echo `echo body`)\nEND\n", "substitution", "pipeline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireShellRejection(t, tc.script, 2, tc.reason, tc.alternative)
		})
	}
}

func TestMalformedCompoundSyntaxBeforeExecution(t *testing.T) {
	for _, tc := range []struct{ name, tail string }{
		{"missing fi", `while false; do if true; then echo body; done`},
		{"missing done", `false && for value in one two; do echo body`},
		{"missing case parenthesis", `false && case x in x echo body ;; esac`},
		{"missing function body", `false && body()`},
		{"unclosed quoted nested substitution", `false && body() { echo "$(echo $(echo body)"; }`},
		{"case separator outside case", `true || echo body ;;`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireShellRejection(t, "echo prefix >prefix; "+tc.tail, 2, "", "")
		})
	}
}

func TestShellReservedWordsAsArguments(t *testing.T) {
	compare(t, `AFS_KEYWORD=for; echo if while case then do done fi "$AFS_KEYWORD" >for; cat for`)
}

func TestUnsupportedCommandOptions(t *testing.T) {
	for _, tc := range []struct {
		script, alternative string
	}{
		{"ls --afs-unknown", "-1"},
		{"cat --afs-unknown a.txt", "-n"},
		{"cat a.txt --afs-unknown", "-n"},
		{"head --afs-unknown a.txt", "-n"},
		{"sort --afs-unknown a.txt", "-r"},
		{"wc --afs-unknown a.txt", "-l"},
		{"grep --afs-unknown alpha a.txt", "Usage: grep"},
		{"rg --afs-unknown alpha a.txt", "unrecognized flag"},
		{"git --afs-unknown status", "git status"},
		{"git status --afs-unknown", "--short"},
		{"git diff --afs-unknown", "--cached"},
		{"git add --afs-unknown a.txt", "git add"},
	} {
		t.Run(tc.script, func(t *testing.T) {
			requireShellRejection(t, tc.script, 0, "afs-unknown", tc.alternative)
		})
	}
}

func TestRipgrepNewlinePatternStatus(t *testing.T) {
	t.Run("escaped newline", func(t *testing.T) {
		script := `rg -e '\x0A' b.txt`
		requireShellRejection(t, script, 2, "literal", "--multiline")
		compare(t, script+`
echo "$?"`)
	})
	t.Run("valid nonmatch", func(t *testing.T) {
		script := `rg -e '^absent$' b.txt`
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		fsys, _ := virtualFixture(t, ctx, false, false)
		var out, diag capture
		status, err := shell.New().Run(ctx, fsys, script, &out, &diag)
		if err != nil || status != 1 || out.data.Len() != 0 || diag.data.Len() != 0 {
			t.Fatalf("%q: want a silent nonmatch with status 1, got status %d, error %v, stdout %q, stderr %q",
				script, status, err, out.data.String(), diag.data.String())
		}
		compare(t, script+`
echo "$?"`)
	})
	for _, tc := range []struct{ name, script string }{
		{"fixed strings treat escape as text", `rg -F -e '\x0A' b.txt`},
		{"escaped backslash is not a newline", `rg -e '\\x0A' b.txt`},
		{"character class only matches newline", `rg -e '[\x0A]' b.txt`},
		{"character class can match within a line", `rg -e '[\x0Ab]' b.txt`},
		{"unicode newline escape", `rg -e '\u000A' b.txt`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			compare(t, tc.script+`
echo "$?"`)
		})
	}
}

// A zero expected status accepts any command failure. Unix tools differ in
// how they number option errors, while shell syntax and search statuses carry
// specific meanings for callers.
func requireShellRejection(t *testing.T, script string, wantStatus int, reason, alternative string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	fsys, _ := virtualFixture(t, ctx, true, false)
	before := fsys.State.Clone()
	var out, diag capture
	status, err := shell.New().Run(ctx, fsys, script, &out, &diag)
	message := diag.data.String()
	stateChanged := !reflect.DeepEqual(before, fsys.State)
	if err != nil || status == 0 || (wantStatus != 0 && status != wantStatus) || message == "" ||
		out.data.Len() != 0 || !strings.Contains(strings.ToLower(message), reason) ||
		!strings.Contains(message, alternative) || stateChanged {
		want := "nonzero"
		if wantStatus != 0 {
			want = strconv.Itoa(wantStatus)
		}
		t.Errorf("%q: want status %s, diagnostic mentioning %q and %q, and unchanged state. Got status %d, error %v, stdout %q, stderr %q, state changed=%v",
			script, want, reason, alternative, status, err, out.data.String(), message, stateChanged)
	}
}
