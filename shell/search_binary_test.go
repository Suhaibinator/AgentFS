package shell

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Suhaibinator/AgentFS/vfs"
)

func TestTextSearchBinaryInput(t *testing.T) {
	ctx := context.Background()
	filesystem, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	const input = "alpha\nalpha\x00beta\n"
	for name, content := range map[string]string{"binary": input, "plain": "alpha\n"} {
		if err := filesystem.WriteFile(ctx, name, []byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	for _, command := range []string{"grep", "rg"} {
		// grep reports a binary match on standard error; rg reports it in
		// place of the line. Listing, counting and -q work as for text.
		note := "binary file matches (found \"\\0\" byte around offset 11)\n"
		matchFile, matchStdin, stdinName := "", "", "(standard input)"
		diagnosticFile, diagnosticStdin := "grep: binary: binary file matches\n", "grep: (standard input): binary file matches\n"
		if command == "rg" {
			matchFile, matchStdin, stdinName = note, note, "<stdin>"
			diagnosticFile, diagnosticStdin = "", ""
		}
		for _, probe := range []struct {
			name       string
			args       []string
			slowRead   bool
			want, diag string
		}{
			{name: "file", args: []string{"alpha", "binary"}, want: matchFile, diag: diagnosticFile},
			{name: "quiet file", args: []string{"-q", "alpha", "binary", "plain"}},
			{name: "file listing", args: []string{"-l", "alpha", "binary"}, want: "binary\n"},
			{name: "file count", args: []string{"-c", "alpha", "binary"}, want: "2\n"},
			{name: "stdin", args: []string{"alpha"}, want: matchStdin, diag: diagnosticStdin},
			{name: "quiet stdin buffered NUL", args: []string{"-q", "alpha"}},
			{name: "quiet stdin later NUL", args: []string{"-q", "alpha"}, slowRead: true},
			{name: "stdin listing", args: []string{"-l", "alpha"}, slowRead: true, want: stdinName + "\n"},
			{name: "text file", args: []string{"-a", "alpha", "binary"}, want: input},
			{name: "text stdin", args: []string{"--text", "alpha"}, want: input},
		} {
			t.Run(command+"/"+probe.name, func(t *testing.T) {
				var stdout, stderr bytes.Buffer
				call := &Call{
					FS: filesystem, Args: probe.args, HasStdin: true,
					Stdin: strings.NewReader(input), Stdout: &stdout, Stderr: &stderr,
				}
				if probe.slowRead {
					call.Stdin = iotest.OneByteReader(call.Stdin)
				}
				err := textCommands()[command](ctx, call)
				if err != nil || stdout.String() != probe.want || stderr.String() != probe.diag {
					t.Fatalf("error = %v, stdout = %q, stderr = %q; want stdout %q, stderr %q", err, stdout.String(), stderr.String(), probe.want, probe.diag)
				}
			})
		}
	}
}

func TestTextSearchDoesNotEmitPartialBinaryLine(t *testing.T) {
	var stdout, stderr bytes.Buffer
	call := &Call{
		Args: []string{"alpha"}, Stdin: strings.NewReader("alpha" + strings.Repeat("x", 8192) + "\x00\n"),
		Stdout: &stdout, Stderr: &stderr,
	}
	if err := grepCommand(context.Background(), call); err != nil || stdout.Len() != 0 || !strings.Contains(stderr.String(), "binary file matches") {
		t.Fatalf("binary search error = %v, stdout length = %d, stderr = %q", err, stdout.Len(), stderr.String())
	}
}
