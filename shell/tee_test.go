package shell

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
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

func TestTeeReadFailureKeepsForwardedBytes(t *testing.T) {
	for _, script := range []string{"tee saved", "tee -a a.txt saved"} {
		t.Run(script, func(t *testing.T) {
			ws := syntaxWorkspace(t)
			engine := New()
			engine.Stdin = func(string, io.Writer) io.Reader {
				return io.MultiReader(strings.NewReader("partial\n"), iotest.ErrReader(syscall.EIO))
			}
			var out, diag strings.Builder
			code, err := engine.Run(t.Context(), ws, script, &out, &diag)
			if err != nil || code != 1 || out.String() != "partial\n" || diag.String() != "tee: read error: Input/output error\n" {
				t.Errorf("tee = %d, %v, stdout %q, stderr %q", code, err, out.String(), diag.String())
			}
			original := "alpha\n"
			if strings.HasPrefix(script, "tee -a") {
				original += "partial\n"
			}
			for name, want := range map[string]string{"saved": "partial\n", "a.txt": original} {
				if data, err := ws.ReadFile(t.Context(), name); err != nil || string(data) != want {
					t.Errorf("%s = %q, %v, want %q", name, data, err, want)
				}
			}
		})
	}
}

func TestTeePendingGitEdits(t *testing.T) {
	// Fill the pipe so the reader runs between tee's first and last blocks.
	for _, tc := range []struct {
		command, status, diagnostic string
	}{
		{"git switch -q --detach v1.0", " M file.txt\n", "git: checkout would overwrite local changes: file.txt\n"},
		{"git add file.txt", "MM file.txt\n", ""},
	} {
		t.Run(tc.command, func(t *testing.T) {
			f := newSwitchFixture(t)
			script := "seq 1 20000 | tee -a file.txt | { read -r line; " + tc.command + "; cat >/dev/null; }; head -n 2 file.txt; tail -n 1 file.txt; git status --short"
			code, out, diag := runScript(t, f.fs, script)
			if code != 0 || out != "second\n1\n20000\n"+tc.status || f.mount().Branch != "main" {
				t.Fatalf("status %d, stdout %q, stderr %q, branch %q", code, out, diag, f.mount().Branch)
			}
			if diag != tc.diagnostic {
				t.Fatalf("unexpected stderr %q", diag)
			}
		})
	}
}

func TestTeeIndependentAppends(t *testing.T) {
	ws := syntaxWorkspace(t)
	script := "seq 1 20000 | tee -a first second | { read -r line; echo private >>first; cat >/dev/null; }"
	if code, out, diag := runScript(t, ws, script); code != 0 || out != "" || diag != "" {
		t.Fatalf("status %d, stdout %q, stderr %q", code, out, diag)
	}
	first, err := ws.ReadFile(t.Context(), "first")
	if err != nil {
		t.Fatal(err)
	}
	second, err := ws.ReadFile(t.Context(), "second")
	if err != nil {
		t.Fatal(err)
	}
	extra := []byte("private\n")
	if bytes.Count(first, extra) != 1 || !bytes.Equal(bytes.Replace(first, extra, nil, 1), second) {
		t.Fatal("a separate append did not stay in its own file")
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
	block := bytes.Repeat([]byte("A"), teeBlockSize)
	limit := 1 + (len(block)+1)*2
	output := teeOutput{
		ctx: t.Context(), input: &limitedBuffer{limit: limit}, remaining: limit,
		fail: func(_ string, err error) error { return err },
	}
	target := func(previous string, copies int) teeTarget {
		file := &redirectFile{limit: limit, data: []byte(previous)}
		return teeTarget{redirectWriter: redirectWriter{file: file, append: true}, copies: copies}
	}
	output.targets = []teeTarget{target("x", 2), target("", 1), target("", 1)}
	if _, err := output.Write(block); err != nil {
		t.Fatal(err)
	}
	if _, err := output.Write([]byte("B")); err != nil {
		t.Fatal(err)
	}
	want := "x" + strings.Repeat("A", teeBlockSize*2) + "BB"
	if got := output.targets[0].file.data; string(got) != want || output.remaining != 0 {
		t.Fatalf("repeated destination: %d bytes, %d left", len(got), output.remaining)
	}
	for _, target := range output.targets[1:] {
		if got := target.file; got.shared != output.input || string(got.data) != string(block)+"B" {
			t.Fatal("empty destinations did not share exactly one copy of the input")
		}
	}
	extra := target("y", 1)
	if err := extra.writeBlock(&output, block); !errors.Is(err, ErrIntermediateLimit) {
		t.Fatalf("combined appends exceeded budget: %v", err)
	}
}

func TestTeePrivateAppends(t *testing.T) {
	for _, tc := range []struct {
		name, previous string
		copies         int
		want           string
	}{
		{"existing", "x", 1, "xabcd"},
		{"repeated", "", 2, "ababcdcd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const limit = 8
			file := &redirectFile{limit: limit, data: []byte(tc.previous)}
			out := teeOutput{
				ctx: t.Context(), input: &limitedBuffer{limit: limit}, remaining: limit,
				targets: []teeTarget{{redirectWriter: redirectWriter{file: file, append: true}, copies: tc.copies}},
				fail:    func(_ string, err error) error { return err },
			}
			for _, block := range []string{"ab", "cd"} {
				if _, err := out.Write([]byte(block)); err != nil {
					t.Fatal(err)
				}
			}
			if string(file.data) != tc.want || file.shared != nil || out.input.Cap() != 0 {
				t.Fatalf("data %q, shared %t, input capacity %d", file.data, file.shared != nil, out.input.Cap())
			}

			// A failed output stops receiving blocks, but the full stream
			// still counts toward the intermediate limit.
			out.targets[0].failed = true
			if _, err := out.Write([]byte("efgh")); err != nil {
				t.Fatal(err)
			}
			if n, err := out.Write([]byte("i")); n != 0 || !errors.Is(err, ErrIntermediateLimit) {
				t.Fatalf("write past input limit = %d, %v", n, err)
			}
		})
	}
}

func TestTeeTruncatedOutput(t *testing.T) {
	const limit = 8
	file := &redirectFile{limit: limit}
	out := teeOutput{
		ctx: t.Context(), input: &limitedBuffer{limit: limit}, remaining: limit,
		targets: []teeTarget{{redirectWriter: redirectWriter{file: file}, copies: 1}},
		fail:    func(_ string, err error) error { return err },
	}
	if _, err := out.Write([]byte("ab")); err != nil {
		t.Fatal(err)
	}
	files := openFiles{"saved": file}
	files.replace("saved", nil)
	if _, err := out.Write([]byte("cd")); err != nil {
		t.Fatal(err)
	}
	if string(file.data) != "\x00\x00cd" || file.shared != nil || out.input.String() != "ab" {
		t.Fatalf("after truncation: data %q, shared %t, input %q", file.data, file.shared != nil, out.input)
	}
}
