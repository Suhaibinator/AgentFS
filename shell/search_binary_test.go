package shell

import (
	"bytes"
	"context"
	"errors"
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
		for _, probe := range []struct {
			name     string
			args     []string
			slowRead bool
			want     string
			exit     int
		}{
			{name: "file", args: []string{"alpha", "binary"}, exit: 2},
			{name: "quiet file", args: []string{"-q", "alpha", "binary", "plain"}, exit: 2},
			{name: "file listing", args: []string{"-l", "alpha", "binary"}, exit: 2},
			{name: "file count", args: []string{"-c", "alpha", "binary"}, exit: 2},
			{name: "stdin", args: []string{"alpha"}, want: "alpha\n", exit: 2},
			{name: "quiet stdin buffered NUL", args: []string{"-q", "alpha"}, exit: 2},
			{name: "quiet stdin later NUL", args: []string{"-q", "alpha"}, slowRead: true, exit: 2},
			{name: "stdin listing", args: []string{"-l", "alpha"}, slowRead: true, exit: 2},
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
				if probe.exit == 2 {
					if !errors.Is(err, Exit(2)) || !strings.Contains(stderr.String(), "NUL byte") || !strings.Contains(stderr.String(), "Use -a or --text") {
						t.Fatalf("binary search error = %v, stderr = %q", err, stderr.String())
					}
				} else if err != nil || stderr.Len() != 0 {
					t.Fatalf("text search error = %v, stderr = %q", err, stderr.String())
				}
				if got := stdout.String(); got != probe.want {
					t.Errorf("stdout = %q, want %q", got, probe.want)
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
	if err := grepCommand(context.Background(), call); !errors.Is(err, Exit(2)) || stdout.Len() != 0 {
		t.Fatalf("binary search error = %v, stdout length = %d, stderr = %q", err, stdout.Len(), stderr.String())
	}
}
