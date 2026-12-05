package shell

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/vfs"
)

func TestShellRun(t *testing.T) {
	ctx := context.Background()
	workspace, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	engine := New()
	engine.Commands["env-value"] = func(_ context.Context, c *Call) error {
		_, err := c.Stdout.Write([]byte(c.FS.State.Env["VALUE"] + "\n"))
		return err
	}
	engine.Commands["both-streams"] = func(_ context.Context, c *Call) error {
		_, stderrErr := c.Stderr.Write([]byte("LONG\n"))
		_, stdoutErr := c.Stdout.Write([]byte("X"))
		return errors.Join(stderrErr, stdoutErr)
	}

	tests := []struct {
		name   string
		script string
		stdout string
		status int
		stderr string
	}{
		{"pipeline and operators", "echo one | cat && echo two; false || echo recovered && echo continued", "one\ntwo\nrecovered\ncontinued\n", 0, ""},
		{"status", "false | true; echo $?; true | false; echo $?", "0\n1\n", 0, ""},
		{"skipped pipeline", "false && unavailable | cat; true || unavailable", "", 0, ""},
		{"virtual state", "mkdir sub; cd sub; echo \"$PWD\"; cd / | cat; pwd", "/sub\n/sub\n", 0, ""},
		{"redirections", "echo data > file.txt; echo more >> file.txt; cat < file.txt", "data\nmore\n", 0, ""},
		{"redirected stderr", "unavailable 2> errors; cat errors", "unavailable: command not found (use help to list available commands)\n", 0, ""},
		{"redirect errors", "cat 2> setup-errors < missing-redirect || grep -c missing-redirect setup-errors", "1\n", 0, ""},
		{"literal redirect", "REDIRECT='two words'; echo literal >$REDIRECT; cat <$REDIRECT", "literal\n", 0, ""},
		{"same input and output", "echo original > same; cat < same > ./same; cat same", "", 0, ""},
		{"same stdout and stderr", "both-streams > both 2>> ./both; cat both", "XONG\n", 0, ""},
		{"glob", "> second.txt; > .hide.txt; echo *.txt '*.txt' \\*.txt .*.txt no-match.*", "file.txt second.txt *.txt *.txt .hide.txt no-match.*\n", 0, ""},
		{"environment", "VALUE='first   last'; VALUE=local env-value; echo $VALUE \"$VALUE\"; env-value", "local\nfirst last first   last\nfirst   last\n", 0, ""},
		{"IFS", "IFS=' :'; SPLIT=' :one::two : '; echo $SPLIT; IFS=; echo $SPLIT", " one  two\n :one::two : \n", 0, ""},
		{"glob character classes", "mkdir patterns; > patterns/apple.txt; > patterns/2.txt; > 'patterns/]'; echo patterns//[[:alpha:]]*.txt patterns/[]]", "patterns//apple.txt patterns/]\n", 0, ""},
		{"quoted heredoc", "cat <<'PATCH' > contents\n${literal}\nPATCH\ncat contents", "${literal}\n", 0, ""},
		{"unquoted heredoc", "cat <<END | cat\n$VALUE\nEND\necho done", "first   last\ndone\n", 0, ""},
		{"continued heredoc", "cat <<-$END\n\tvalue=\\\n\t$VALUE\n\t$END", "value=\tfirst   last\n", 0, ""},
		{"patch heredoc", "apply_patch <<'PATCH'\n*** Begin Patch\n*** Add File: made\n+hello\n*** End Patch\nPATCH\ncat made", "hello\n", 0, ""},
		{"parse before effects", "echo bad > file.txt; echo \"", "", 2, "unclosed quote"},
		{"effects after parse error", "cat file.txt", "data\nmore\n", 0, ""},
		{"unsupported syntax", "echo $(pwd)", "", 2, "substitution"},
		{"unregistered command", "/bin/sh", "", 127, "command not found"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out, diagnostic bytes.Buffer
			status, err := engine.Run(ctx, workspace, tt.script, &out, &diagnostic)
			if err != nil || status != tt.status || out.String() != tt.stdout || !strings.Contains(diagnostic.String(), tt.stderr) || tt.stderr == "" && diagnostic.Len() > 0 {
				t.Fatalf("Run(%q) = status %d, error %v, stdout %q, stderr %q", tt.script, status, err, out.String(), diagnostic.String())
			}
		})
	}
}

func TestHelpDescribesRegisteredCommands(t *testing.T) {
	workspace, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	e := New()
	for name := range e.Commands {
		if commandForms[name] == "" {
			t.Errorf("missing built-in usage for %s", name)
		}
	}
	delete(e.Commands, "tree")
	e.Commands["example"] = func(context.Context, *Call) error { return nil }
	var out, diagnostic bytes.Buffer
	code, err := e.Run(context.Background(), workspace, "help | grep -w example; help example; help head", &out, &diagnostic)
	if err != nil || code != 0 || diagnostic.Len() > 0 {
		t.Fatalf("help: status %d, error %v, stderr %q", code, err, diagnostic.String())
	}
	list, details, ok := strings.Cut(out.String(), "\n")
	if !ok || strings.Contains(" "+list+" ", " tree ") || !strings.Contains(" "+list+" ", " example ") ||
		details != "example is registered by the host\nhead [-n COUNT] [FILE ...]\n" {
		t.Fatalf("unexpected help output: %q", out.String())
	}
}

func TestPipelinePreservesUnsupportedOptionDiagnostic(t *testing.T) {
	workspace, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var out, diagnostic bytes.Buffer
	code, err := New().Run(context.Background(), workspace, "rg --unknown | cat", &out, &diagnostic)
	if err != nil || code != 0 || out.Len() != 0 || !strings.Contains(diagnostic.String(), "--unknown") ||
		!strings.Contains(diagnostic.String(), "rg --help") {
		t.Fatalf("status %d, error %v, stdout %q, stderr %q", code, err, out.String(), diagnostic.String())
	}
}

func TestShellLimits(t *testing.T) {
	workspace, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	engine := New()
	engine.MaxIntermediateBytes = 4
	var out, diagnostic bytes.Buffer
	if code, err := engine.Run(context.Background(), workspace, "echo excess | cat", &out, &diagnostic); code != 1 || !errors.Is(err, ErrIntermediateLimit) || out.Len() != 0 {
		t.Fatalf("expected pipeline output limit, got status %d, error %v, stdout %q", code, err, out.String())
	}
	if code, err := engine.Run(context.Background(), workspace, strings.Repeat(" ", maxScriptBytes+1), &out, &diagnostic); code != 2 || err != nil {
		t.Fatalf("expected shell input limit, got status %d, error %v", code, err)
	}
}

func TestUnsupportedShellSyntaxIsRejectedBeforeExecution(t *testing.T) {
	tests := []struct {
		name, script, diagnostic string
	}{
		{"command substitution", "echo $(pwd)", "Use a pipeline"},
		{"backticks", "echo `pwd`", "command substitution"},
		{"arithmetic expansion", "echo $((2 + 3))", "Compute the value separately"},
		{"arithmetic command", "((2 + 3))", "shell arithmetic"},
		{"parameter operators", "echo ${VALUE:-fallback}", "Use $NAME"},
		{"positional parameter", "echo $1", "Use a named variable"},
		{"dollar quoting", "echo $'value'", "Use single quotes or double quotes"},
		{"bare tilde", "echo ~", "Use an explicit workspace path"},
		{"tilde path", "cd ~/workspace", "tilde expansion"},
		{"tilde redirect", "cat <~alice/workspace", "tilde expansion"},
		{"tilde assignment", "PATH_VALUE=path:~/workspace", "tilde expansion"},
		{"brace list", "echo prefix{a,b}suffix", "List the alternatives explicitly"},
		{"brace with quoted element", "echo {a,'b c'}", "brace expansion"},
		{"brace numeric range", "echo {-3..9..2}", "brace expansion"},
		{"brace character range", "echo {a..z}", "brace expansion"},
		{"brace assignment", "VALUE={a,b}", "brace expansion"},
		{"for", "for x in example; do echo $x; done", "\"for\""},
		{"while", "while false; do echo example; done", "\"while\""},
		{"if", "if true; then echo example; fi", "\"if\""},
		{"case", "case example in example) echo example;; esac", "\"case\""},
		{"function", "f() { echo example; }", "functions"},
		{"brace group", "{ echo example; }", "grouping"},
		{"parenthesis group", "(echo example)", "grouping"},
		{"negation", "! true", "Use ||"},
		{"extended test", "[[ example == example ]]", "extended shell tests"},
		{"background", "echo example&", "Use ; or &&"},
		{"arbitrary descriptor", "echo example 12>extra", "redirection \"12>\""},
		{"descriptor duplication", "echo example 2>&1", "redirection \"2>&\""},
		{"combined output", "echo example&>extra", "redirection \"&>\""},
		{"read and write", "cat <>extra", "redirection \"<>\""},
		{"here-string", "cat <<<example", "redirection \"<<<\""},
		{"process substitution", "cat <(echo example)", "process substitution"},
		{"stderr pipeline", "echo example |& cat", "Redirect stderr with 2>"},
		{"heredoc in skipped branch", "true || cat <<END\n$(pwd)\nEND", "command substitution"},
		{"heredoc backticks", "cat <<END\n`pwd`\nEND", "command substitution"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			workspace, err := vfs.Open(vfs.NewState(), nil)
			if err != nil {
				t.Fatal(err)
			}
			var out, diagnostic bytes.Buffer
			script := "VALUE=changed; mkdir created; echo ran; " + tt.script
			code, err := New().Run(context.Background(), workspace, script, &out, &diagnostic)
			if err != nil || code != 2 || out.Len() > 0 || !strings.Contains(diagnostic.String(), tt.diagnostic) {
				t.Fatalf("Run(%q) = status %d, error %v, stdout %q, stderr %q", script, code, err, out.String(), diagnostic.String())
			}
			if len(workspace.State.Overlay) != 0 || workspace.State.Env["VALUE"] != "" {
				t.Fatal("commands ran before the unsupported syntax was rejected")
			}
		})
	}
}

func TestTildeAndBraceLiterals(t *testing.T) {
	workspace, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	script := "VALUE='~/path'; echo { } {} {x} {1...3} {a\\,b} '{a,b}' '~' \\~ a~ ~\"/path\" A=~/path \"$VALUE\"; cat <<~\n~ {a,b}\n~\ncat <<{a,b}\nbody\n{a,b}"
	var out, diagnostic bytes.Buffer
	status, err := New().Run(context.Background(), workspace, script, &out, &diagnostic)
	if want := "{ } {} {x} {1...3} {a,b} {a,b} ~ ~ a~ ~/path A=~/path ~/path\n~ {a,b}\nbody\n"; err != nil || status != 0 || diagnostic.Len() != 0 || out.String() != want {
		t.Fatalf("Run(%q) = status %d, error %v, stdout %q, stderr %q", script, status, err, out.String(), diagnostic.String())
	}
}

func TestUnsupportedShellSyntaxCanBeQuotedAsLiteralText(t *testing.T) {
	workspace, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	script := "echo if while '$(pwd)' '`pwd`' '2>&1' '$1' \\& '{x,y}'; cat <<'END'\n$(pwd)\nEND"
	var out, diagnostic bytes.Buffer
	status, err := New().Run(context.Background(), workspace, script, &out, &diagnostic)
	if err != nil || status != 0 || diagnostic.Len() != 0 || out.String() != "if while $(pwd) `pwd` 2>&1 $1 & {x,y}\n$(pwd)\n" {
		t.Fatalf("Run(%q) = status %d, error %v, stdout %q, stderr %q", script, status, err, out.String(), diagnostic.String())
	}
}
