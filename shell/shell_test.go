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
		{"redirected stderr", "unavailable 2> errors; cat errors", "unavailable: command not found\n", 0, ""},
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
