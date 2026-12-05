package shell

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/vfs"
)

func runScript(t *testing.T, workspace *vfs.FS, script string) (int, string, string) {
	t.Helper()
	var out, diagnostic bytes.Buffer
	status, err := New().Run(context.Background(), workspace, script, &out, &diagnostic)
	if err != nil {
		t.Fatalf("Run(%q): %v", script, err)
	}
	return status, out.String(), diagnostic.String()
}

func syntaxWorkspace(t *testing.T) *vfs.FS {
	t.Helper()
	workspace, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, dir := range []string{"/w/dir/sub"} {
		if err := workspace.Mkdir(ctx, dir, true); err != nil {
			t.Fatal(err)
		}
	}
	for name, data := range map[string]string{"/w/a.txt": "alpha\n", "/w/dir/a.txt": "inner\n", "/w/.hidden": ""} {
		if err := workspace.WriteFile(ctx, name, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := workspace.Chdir(ctx, "/w"); err != nil {
		t.Fatal(err)
	}
	return workspace
}

func TestShellSyntaxFeatures(t *testing.T) {
	tests := []struct {
		name, script, stdout string
		status               int
		stderr               string
	}{
		{"brace group cwd", "{ cd dir; cat a.txt; }; pwd", "inner\n/w/dir\n", 0, ""},
		{"brace group redirect", "{ echo one; echo two >&2; } > out 2>&1; cat out", "one\ntwo\n", 0, ""},
		{"brace group input", "{ cat; } < a.txt", "alpha\n", 0, ""},
		{"nested brace group", "{ { echo in; }; echo out; } | cat", "in\nout\n", 0, ""},
		{"brace group in pipeline is a subshell", "echo x | { cd dir; cat; }; pwd", "x\n/w\n", 0, ""},
		{"closing brace as argument", "{ echo }; }", "}\n", 0, ""},
		{"group status", "{ true; false; }; echo $?", "1\n", 0, ""},
		{"exit stops script", "echo a; exit 3; echo b", "a\n", 3, ""},
		{"exit uses last status", "false || exit; echo b", "", 1, ""},
		{"exit wraps status", "exit 257", "", 1, ""},
		{"exit in pipeline", "exit 4 | cat; echo $?", "0\n", 0, ""},
		{"exit last in pipeline", "true | exit 4; echo $?", "4\n", 0, ""},
		{"exit in group writes redirect", "{ echo kept; exit 5; } > out; echo no", "", 5, ""},
		{"exit bad operand", "exit nope; echo no", "", 2, "numeric argument required"},
		{"errexit", "set -e; echo a; false; echo b", "a\n", 1, ""},
		{"errexit ignores and-or prefix", "set -e; false && true; false || true; echo ok", "ok\n", 0, ""},
		{"errexit last of and-or list", "set -e; true && false; echo no", "", 1, ""},
		{"errexit ignored in group condition", "set -e; { false; echo in; } || echo or; echo after", "in\nafter\n", 0, ""},
		{"errexit in group", "set -e; { false; echo no; }; echo no", "", 1, ""},
		{"errexit pipeline status", "set -e; false | true; echo ok", "ok\n", 0, ""},
		{"errexit off", "set -e; set +e; false; echo ok", "ok\n", 0, ""},
		{"errexit long form", "set -o errexit; false; echo no", "", 1, ""},
		{"pipefail", "set -o pipefail; false | true; echo $?", "1\n", 0, ""},
		{"set in pipeline is isolated", "set -e | true; false; echo ok", "ok\n", 0, ""},
		{"nounset", "set -u; echo \"$MISSING\"; echo no", "", 127, "MISSING: unbound variable"},
		{"nounset set variable", "set -eu; X=1; echo $X $# \"$@\"", "1 0\n", 0, ""},
		{"set unsupported option stops", "set -x; echo no", "", 2, "unsupported"},
		{"set positional stops", "set -- a; echo no", "", 2, "positional"},
		{"export", "export A=1 B; echo $A; export -p", "1\nexport A='1'\n", 0, ""},
		{"export invalid", "export 1A=2; echo $?", "1\n", 0, "not a valid identifier"},
		{"positional parameters", "echo \"[$1][$#][$*][$@]\" $@ \"$@\" ${1} end", "[][0][][] end\n", 0, ""},
		{"quoted at keeps other quotes", "echo \"$@\"\"\" x", " x\n", 0, ""},
		{"process id", "echo $$ ${$}", processID + " " + processID + "\n", 0, ""},
		{"dot glob", "echo .* dir/.*", ". .. .hidden dir/. dir/..\n", 0, ""},
		{"tilde", "HOME=/w/dir; echo ~ ~/x a~ '~' \"~\" ~\"/q\"; cd ~; pwd", "/w/dir /w/dir/x a~ ~ ~ ~/q\n/w/dir\n", 0, ""},
		{"tilde assignment", "HOME=/h; P=~/a:~/b; echo $P", "/h/a:/h/b\n", 0, ""},
		{"tilde needs home", "echo ~; echo $?", "1\n", 0, "HOME"},
		{"tilde is not split or globbed", "HOME='/w/*  x'; echo ~", "/w/*  x\n", 0, ""},
		{"cd dash", "cd dir; cd sub; cd -; echo $OLDPWD", "/w/dir\n/w/dir/sub\n", 0, ""},
		{"cd dash unset", "cd -", "", 1, "OLDPWD not set"},
		{"cd home", "HOME=/w/dir; cd; pwd", "/w/dir\n", 0, ""},
		{"cd home unset", "cd dir; cd; echo \"$?/$PWD/$OLDPWD\"", "1//w/dir//w\n", 0, "HOME not set"},
		{"fd redirects", "echo a 1>o; echo b 1>>o; cat 0<o", "a\nb\n", 0, ""},
		{"fd duplication order", "cat missing 2>&1 >/dev/null; cat missing >/dev/null 2>&1; echo $?", "cat: stat /w/missing: file does not exist\n1\n", 0, ""},
		{"stdout to stderr", "echo moved 2>e >&2; cat e", "moved\n", 0, ""},
		{"dev null", "echo x > /dev/null; cat /dev/null < /dev/null; grep -c x /dev/null; ls /dev", "0\nnull\n", 0, ""},
		{"dev null is reserved", "rm /dev/null; mkdir /dev/x; echo y > /dev/z; cat /dev/null", "", 0, "read-only"},
		{"echo escapes", "echo -e 'a\\tb\\x41\\0101\\u00e9\\\\\\q'; echo -ne 'x\\cy'; echo -E 'p\\tq'", "a\tbAAé\\\\q\nxp\\tq\n", 0, ""},
		{"echo repeated options", "echo -n -n x", "x", 0, ""},
		{"echo separate options", "echo -n -E -e 'x\\ty' -E", "x\ty -E", 0, ""},
		{"assignment braces are literal", "A={x,y} B=p{q}; echo \"$A $B\"", "{x,y} p{q}\n", 0, ""},
		{"export operands are assignments", "HOME=/h; V='a  *'; export A=~:~/b B={x,y} C=$V; echo \"$A|$B|$C\"", "/h:/h/b|y|a  *\n", 0, ""},
		{"export of an expanded word is not a declaration", "E=export V='a 1'; $E C=$V", "", 1, "not a valid identifier"},
		{"prefix assignments persist before special builtins", "A=1 export B=2; C=3 set -e; echo \"$A$B$C\"", "123\n", 0, ""},
		{"prefix assignments are temporary before other commands", "A=0; A=1 B=2 true; echo \"[$A][$B]\"", "[0][]\n", 0, ""},
		{"temporary assignment keeps command changes", "X=1 cd dir; echo \"[$X][$OLDPWD]\"", "[][/w]\n", 0, ""},
		{"group shares redirected input", "{ head -n 1; cat; } < o; { head -n 2 | cat; head -n 1; cat; } < o", "1\n2\n3\n1\n2\n3\n", 0, ""},
		{"pipe input is not repositioned", "cat o | { head -n 1; cat; }", "1\n", 0, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			workspace := syntaxWorkspace(t)
			if err := workspace.WriteFile(context.Background(), "/w/o", []byte("1\n2\n3\n")); err != nil {
				t.Fatal(err)
			}
			status, out, diagnostic := runScript(t, workspace, tt.script)
			if status != tt.status || out != tt.stdout || !strings.Contains(diagnostic, tt.stderr) || tt.stderr == "" && diagnostic != "" {
				t.Fatalf("Run(%q) = status %d, stdout %q, stderr %q; want status %d, stdout %q, stderr containing %q", tt.script, status, out, diagnostic, tt.status, tt.stdout, tt.stderr)
			}
		})
	}
}

func TestShellSyntaxRejections(t *testing.T) {
	for _, tc := range []struct{ script, diagnostic string }{
		{"{ echo x", "without matching"},
		{"{ }", "statement list"},
		{"echo x; }", "close a block"},
		{"{ echo x; } y", "statements must be separated"},
		{"if true; then echo", "must end with `fi`"},
		{"echo x 3>&1", `redirection "3>"`},
		{"echo x >&file", "needs descriptor 1 or 2"},
		{"echo x 0>out", `redirection "0>"`},
		{"cat 2<in", `redirection "2<"`},
		{"cat <&0", `redirection "<&"`},
		{"echo ~alice/x", "tilde expansion of \"~alice\""},
		{"echo $0", "special parameter"},
		{strings.Repeat("{ ", maxGroupDepth+1) + "true" + strings.Repeat("; }", maxGroupDepth+1), "nested more than"},
	} {
		t.Run(tc.script, func(t *testing.T) {
			workspace := syntaxWorkspace(t)
			status, out, diagnostic := runScript(t, workspace, "mkdir ran; "+tc.script)
			if status != 2 || out != "" || !strings.Contains(diagnostic, tc.diagnostic) {
				t.Fatalf("Run(%q) = status %d, stdout %q, stderr %q; want a parse error mentioning %q", tc.script, status, out, diagnostic, tc.diagnostic)
			}
			if _, err := workspace.Stat(context.Background(), "/w/ran"); err == nil {
				t.Fatal("a command ran before the syntax error was reported")
			}
		})
	}
}

// OLDPWD lives in the session environment, so cd - works in a later call
// after the state is serialized.
func TestOldPWDPersists(t *testing.T) {
	workspace := syntaxWorkspace(t)
	if status, _, diagnostic := runScript(t, workspace, "cd dir"); status != 0 {
		t.Fatal(diagnostic)
	}
	encoded, err := json.Marshal(workspace.State)
	if err != nil {
		t.Fatal(err)
	}
	var restored vfs.State
	if err := json.Unmarshal(encoded, &restored); err != nil {
		t.Fatal(err)
	}
	reopened, err := vfs.Open(&restored, nil)
	if err != nil {
		t.Fatal(err)
	}
	if status, out, diagnostic := runScript(t, reopened, "cd -"); status != 0 || out != "/w\n" || reopened.State.Cwd != "/w" {
		t.Fatalf("cd - = status %d, stdout %q, stderr %q, cwd %q", status, out, diagnostic, reopened.State.Cwd)
	}
}
