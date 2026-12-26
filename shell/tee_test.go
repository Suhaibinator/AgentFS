package shell

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"strings"
	"testing"
)

func TestTeeDestinations(t *testing.T) {
	ctx := t.Context()
	workspace := syntaxWorkspace(t)
	if err := workspace.WriteFileMode(ctx, "locked", []byte("kept"), 0444); err != nil {
		t.Fatal(err)
	}
	if err := workspace.WriteLink(ctx, "link", []byte("a.txt"), fs.ModeSymlink|0777); err != nil {
		t.Fatal(err)
	}
	code, out, diag := runScript(t, workspace, `printf 'data\000' | tee locked ok link /dev/null dir nope/file`)
	if code != 1 || out != "data\x00" {
		t.Fatalf("tee = %d, %q, %q", code, out, diag)
	}
	for _, name := range []string{"locked", "link", "dir", "nope/file"} {
		if !strings.Contains(diag, "tee: "+name+": ") {
			t.Errorf("missing diagnostic for %s in %q", name, diag)
		}
	}
	for name, want := range map[string]string{"locked": "kept", "a.txt": "alpha\n", "ok": "data\x00", "link": "a.txt"} {
		got, err := workspace.ReadBlob(ctx, name)
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v, want %q", name, got, err, want)
		}
	}
}

func TestTeeLimitsAndEarlyReader(t *testing.T) {
	for script, input := range map[string]string{
		"tee saved": "123456789", "tee -a a.txt": "123", "tee -a saved ./saved": "12345",
	} {
		t.Run(script, func(t *testing.T) {
			e := New()
			e.MaxIntermediateBytes = 8
			e.Stdin = func(string, io.Writer) io.Reader {
				return strings.NewReader(input)
			}
			workspace := syntaxWorkspace(t)
			code, err := e.Run(t.Context(), workspace, script, io.Discard, io.Discard)
			if code == 0 || !errors.Is(err, ErrIntermediateLimit) {
				t.Fatalf("got status %d, %v", code, err)
			}
		})
	}
	workspace := syntaxWorkspace(t)
	code, out, diag := runScript(t, workspace, `set -o pipefail; seq 1 1000000 | tee prefix | head -n 1`)
	data, err := workspace.ReadFile(t.Context(), "prefix")
	if code != 141 || out != "1\n" || diag != "" || err != nil || !bytes.HasPrefix(data, []byte("1\n2\n")) || len(data) > pipeCapacity {
		t.Fatalf("early reader = %d, %q, %q, %d cached bytes, %v", code, out, diag, len(data), err)
	}
}

func TestTeeCancelsBeforeOpening(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	workspace := syntaxWorkspace(t)
	err := teeCommand(ctx, &Call{FS: workspace, Args: []string{"a.txt"}})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if data, err := workspace.ReadFile(t.Context(), "a.txt"); err != nil || string(data) != "alpha\n" {
		t.Fatalf("after cancellation = %q, %v", data, err)
	}
}

func TestTeeAppendBudget(t *testing.T) {
	input := bytes.Repeat([]byte("A"), teeBlockSize)
	input = append(input, 'B')
	limit := 1 + len(input)*2
	remaining := limit
	got, err := teeAppend([]byte("x"), input, 2, limit, &remaining)
	want := "x" + strings.Repeat("A", teeBlockSize*2) + "BB"
	if err != nil || string(got) != want || remaining != 0 {
		t.Fatalf("repeated destination: %d bytes, %d left, %v", len(got), remaining, err)
	}
	if _, err := teeAppend([]byte("y"), input, 1, limit, &remaining); !errors.Is(err, ErrIntermediateLimit) {
		t.Fatalf("combined appends exceeded budget: %v", err)
	}
	got, err = teeAppend(nil, input, 1, limit, &remaining)
	if err != nil || !bytes.Equal(got, input) || remaining != 0 {
		t.Fatalf("shared input: %d bytes, %d left, %v", len(got), remaining, err)
	}
}
