package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

const grepStdinNote = "grep: reading standard input, which is empty in agentfs-shell; pass a file or use a pipe\n"

func TestInteractiveEmptyStdinNote(t *testing.T) {
	var stdout, stderr bytes.Buffer
	input := "grep go\n" +
		"echo $?\n" +
		"echo go | grep go\n" +
		"grep go <<EOF\ngo\nEOF\n" +
		"echo go >/tmp/f; grep go </tmp/f\n" +
		"grep go /tmp/f 2>/dev/null; cat </dev/null\n" +
		"cat 2>/dev/null\n"
	code := realMain(context.Background(), []string{"--state", statePath(t)}, strings.NewReader(input), &stdout, &stderr, true)
	if code != 0 || stdout.String() != "1\ngo\ngo\ngo\ngo\n" {
		t.Fatalf("got exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
	// Only the first grep reads the empty standard input. The note goes to
	// the command's standard error, which the last line discards.
	if strings.Count(stderr.String(), "standard input") != 1 || !strings.Contains(stderr.String(), "agentfs:/$ "+grepStdinNote+"agentfs:/ [1]$ ") {
		t.Fatalf("stderr %q does not hold one note %q", stderr.String(), grepStdinNote)
	}
}

func TestNoEmptyStdinNoteWithoutPrompt(t *testing.T) {
	for _, got := range []result{
		shellRun(t, "", "--state", statePath(t), "-c", "grep go; cat"),
		shellRun(t, "grep go\ncat\n", "--state", statePath(t)),
	} {
		if got.code != 0 || got.stdout != "" || got.stderr != "" {
			t.Fatalf("got stdout %q, exit %d, stderr %q", got.stdout, got.code, got.stderr)
		}
	}
}
