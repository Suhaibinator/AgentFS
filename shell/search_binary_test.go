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

// ripgrep drops a UTF-8 byte-order mark before it searches an input, so
// anchors match line 1 and the mark is not printed. GNU grep keeps it.
func TestTextSearchUTF8ByteOrderMark(t *testing.T) {
	ctx := context.Background()
	filesystem, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"dir", "early"} {
		if err := filesystem.Mkdir(ctx, dir, false); err != nil {
			t.Fatal(err)
		}
	}
	const bom = "\xef\xbb\xbf"
	for name, content := range map[string]string{
		"bom.txt":        bom + "alpha\nalpha beta\n",
		"binary.txt":     bom + "alpha\nb\x00\nalpha\n",
		"dir/bom.txt":    bom + "alpha\n",
		"dir/binary.txt": bom + "alpha\nb\x00\nalpha\n",
		"twice.txt":      bom + bom + "alpha\n",
		// The first line after the mark fits in the three sniffed bytes.
		"early/early.txt": bom + "a\nb\x00\n",
	} {
		if err := filesystem.WriteFile(ctx, name, []byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	for _, probe := range []struct {
		command string
		args    []string
		stdin   string
		want    string
		status  int
	}{
		{command: "rg", args: []string{"-x", "alpha", "bom.txt"}, want: "alpha\n"},
		{command: "rg", args: []string{"-n", "^alpha$", "bom.txt"}, want: "1:alpha\n"},
		{command: "rg", args: []string{"-n", "beta", "bom.txt"}, want: "2:alpha beta\n"},
		{command: "rg", args: []string{"-l", "^alpha$", "bom.txt"}, want: "bom.txt\n"},
		{command: "rg", args: []string{"alpha", "bom.txt"}, want: "alpha\nalpha beta\n"},
		{command: "rg", args: []string{"-x", "alpha"}, stdin: bom + "alpha\n", want: "alpha\n"},
		{command: "rg", args: []string{"-x", "alpha", "twice.txt"}, status: 1},
		{command: "rg", args: []string{"-a", "^alpha$", "binary.txt"}, want: "alpha\nalpha\n"},
		// The NUL offset counts from the end of the mark, and no line is
		// searched before the NUL check because the sniffed bytes were it.
		{command: "rg", args: []string{"alpha", "binary.txt"}, want: "binary file matches (found \"\\0\" byte around offset 7)\n"},
		{command: "rg", args: []string{"alpha"}, stdin: bom + "alpha\nb\x00\n", want: "binary file matches (found \"\\0\" byte around offset 7)\n"},
		{command: "rg", args: []string{"^alpha", "dir"}, want: "dir/bom.txt:alpha\n"},
		// A line that would fit in the sniffed bytes is not searched early
		// either, because those bytes were the mark.
		{command: "rg", args: []string{"a"}, stdin: bom + "a\nb\x00\n", want: "binary file matches (found \"\\0\" byte around offset 3)\n"},
		{command: "rg", args: []string{"a", "early"}, status: 1},
		{command: "grep", args: []string{"-x", "alpha", "bom.txt"}, status: 1},
		{command: "grep", args: []string{"-c", "alpha"}, stdin: bom + "alpha\n", want: "1\n"},
	} {
		t.Run(probe.command+" "+strings.Join(probe.args, " "), func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			call := &Call{
				FS: filesystem, Args: probe.args, HasStdin: probe.stdin != "",
				Stdin: strings.NewReader(probe.stdin), Stdout: &stdout, Stderr: &stderr,
			}
			err := textCommands()[probe.command](ctx, call)
			status := 0
			if exit, ok := err.(exitError); ok {
				status, err = int(exit), nil
			}
			if err != nil || status != probe.status || stdout.String() != probe.want || stderr.Len() != 0 {
				t.Fatalf("error = %v, status = %d, stdout = %q, stderr = %q; want status %d, stdout %q", err, status, stdout.String(), stderr.String(), probe.status, probe.want)
			}
		})
	}
}
