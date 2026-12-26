package shell

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"strings"
	"testing"
	"testing/iotest"
)

func TestDiffCommand(t *testing.T) {
	for _, tc := range []struct {
		script string
		status int
		want   string
	}{
		{"diff -s a.txt a.txt", 0, "Files a.txt and a.txt are identical\n"},
		{"diff -q -L a -L b a.txt dir/a.txt", 1, "Files a and b differ\n"},
		{"diff -u -L a -L b a.txt dir/a.txt", 1, "--- a\n+++ b\n@@ -1 +1 @@\n-alpha\n+inner\n"},
		{"printf 'alpha' | diff - a.txt", 1, "1c1\n< alpha\n\\ No newline at end of file\n---\n> alpha\n"},
		{"printf 'a\\nb\\nc\\n' | diff .hidden -", 1, "0a1,3\n> a\n> b\n> c\n"},
		{"diff -N a.txt absent", 1, "1d0\n< alpha\n"},
		{"printf 'one\\r\\ntwo\\r\\n' | diff --strip-trailing-cr - a.txt", 1, "1,2c1\n< one\n< two\n---\n> alpha\n"},
		{"printf 'alpha\\r\\n' | diff --strip-trailing-cr - a.txt", 0, ""},
		{"printf 'a\\0b' | diff -Lold -Lnew - a.txt", 1, "Binary files old and new differ\n"},
		{"set -o pipefail; seq 50000 >file; diff .hidden file | head -n 2", 141, "0a1,50000\n> 1\n"},
	} {
		t.Run(tc.script, func(t *testing.T) {
			status, out, diag := runScript(t, syntaxWorkspace(t), tc.script)
			if status != tc.status || out != tc.want || diag != "" {
				t.Fatalf("got status %d stdout %q stderr %q; want status %d stdout %q", status, out, diag, tc.status, tc.want)
			}
		})
	}
}

func TestDiffDiagnostics(t *testing.T) {
	for _, tc := range []struct{ script, reason string }{
		{"diff", "expected two files"},
		{"diff a.txt dir/a.txt extra", "expected two files"},
		{"diff -U-1 a.txt dir/a.txt", "invalid context length"},
		{"diff --unified=NaN a.txt dir/a.txt", "invalid context length"},
		{"diff -L one -L two -L three a.txt dir/a.txt", "too many file labels"},
		{"diff --bad a.txt dir/a.txt", "unsupported option"},
		{"diff -U", "requires a value"},
		{"diff dir a.txt", "Is a directory"},
		{"diff missing a.txt", "No such file or directory"},
		{"diff -N missing absent", "No such file or directory"},
	} {
		t.Run(tc.script, func(t *testing.T) {
			status, out, diag := runScript(t, syntaxWorkspace(t), tc.script)
			if status != 2 || out != "" || !strings.HasPrefix(diag, "diff: ") || !strings.Contains(diag, tc.reason) {
				t.Fatalf("got status %d stdout %q stderr %q; want status 2 and %q", status, out, diag, tc.reason)
			}
		})
	}
}

func TestDiffVirtualLabelsAndLinks(t *testing.T) {
	ws, _, _ := gitFixture(t)
	ctx := t.Context()
	if err := ws.WriteFile(ctx, "new file", []byte("updated\n")); err != nil {
		t.Fatal(err)
	}
	if err := ws.WriteLink(ctx, "link", []byte("new file"), fs.ModeSymlink|0777); err != nil {
		t.Fatal(err)
	}
	const header = "--- file.txt\t1970-01-01 00:00:00.000000000 +0000\n"
	for _, name := range []string{"link", `"new file"`} {
		status, out, diag := runScript(t, ws, "diff -u file.txt "+name)
		want := header + "+++ " + name + "\t1970-01-01 00:00:00.000000001 +0000\n@@ -1 +1 @@\n-base\n+updated\n"
		if status != 1 || diag != "" || out != want {
			t.Errorf("got status %d stdout %q stderr %q; want %q", status, out, diag, want)
		}
	}
	if err := ws.WriteLink(ctx, "external", []byte("/outside"), fs.ModeSymlink|0777); err != nil {
		t.Fatal(err)
	}
	status, out, diag := runScript(t, ws, "diff -N external file.txt")
	if status != 2 || out != "" || diag != "diff: external: Permission denied\n" {
		t.Fatalf("cross-mount link: status %d stdout %q stderr %q", status, out, diag)
	}
}

func TestDiffInputFailures(t *testing.T) {
	call := &Call{FS: syntaxWorkspace(t), Args: []string{"-", "a.txt"}, Stdout: io.Discard}
	var diag bytes.Buffer
	call.Stderr = &diag
	call.Stdin = iotest.ErrReader(errors.New("internal reason"))
	err := diffCommand(t.Context(), call)
	if !errors.Is(err, Exit(2)) || diag.String() != "diff: -: Input/output error\n" {
		t.Fatalf("failed read: %v, %q", err, &diag)
	}
	diag.Reset()
	call.Stdin = iotest.ErrReader(context.Canceled)
	if err := diffCommand(t.Context(), call); !errors.Is(err, context.Canceled) || diag.Len() != 0 {
		t.Fatalf("canceled read: %v, %q", err, &diag)
	}
	if err := call.FS.WriteFileMode(t.Context(), "denied", []byte("unreadable"), 0o200); err != nil {
		t.Fatal(err)
	}
	status, out, message := runScript(t, call.FS, "diff -N denied a.txt")
	if status != 2 || out != "" || message != "diff: denied: Permission denied\n" {
		t.Fatalf("read denied: status %d stdout %q stderr %q", status, out, message)
	}
}

func TestDiffLimits(t *testing.T) {
	ws := syntaxWorkspace(t)
	data := bytes.Repeat([]byte("x\n"), maxDiffLines+1)
	for _, count := range []int{maxDiffLines, maxDiffLines + 1} {
		full := data[:2*count]
		unterminated := full[:len(full)-1]
		over := count > maxDiffLines
		if tooManyDiffLines(full) != over || tooManyDiffLines(unterminated) != over {
			t.Fatalf("incorrect limit for %d lines", count)
		}
	}
	if err := ws.WriteFile(t.Context(), "many", data); err != nil {
		t.Fatal(err)
	}
	if err := ws.WriteFile(t.Context(), "binary", append([]byte{0}, data...)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		script string
		status int
		want   string
	}{
		{"diff -u many a.txt", 2, ""},
		{"diff -a a.txt binary", 2, ""},
		{"diff many many", 0, ""},
		{"diff -q many a.txt", 1, "Files many and a.txt differ\n"},
		{"diff binary a.txt", 1, "Binary files binary and a.txt differ\n"},
	} {
		status, out, diag := runScript(t, ws, tc.script)
		if status != tc.status || out != tc.want || strings.Contains(diag, "diff -q") != (tc.status == 2) {
			t.Errorf("%s: status %d stdout %.80q stderr %q", tc.script, status, out, diag)
		}
	}
	engine := New()
	engine.MaxIntermediateBytes = 4
	engine.Stdin = func(string, io.Writer) io.Reader { return strings.NewReader("alpha\n") }
	var diag bytes.Buffer
	status, err := engine.Run(t.Context(), ws, "diff - a.txt", io.Discard, &diag)
	if err != nil || status != 2 || diag.String() != "diff: standard input exceeds 4 bytes\n" {
		t.Fatalf("stdin limit: status %d error %v stderr %q", status, err, &diag)
	}
}

func TestDiffLongLinePipeline(t *testing.T) {
	ws := syntaxWorkspace(t)
	if err := ws.WriteFile(t.Context(), "long", bytes.Repeat([]byte{'x'}, 512<<10)); err != nil {
		t.Fatal(err)
	}
	engine := New()
	engine.MaxIntermediateBytes = 128 << 10
	var out, diag bytes.Buffer
	status, err := engine.Run(t.Context(), ws, "set -o pipefail; diff .hidden long | head -n 1", &out, &diag)
	if err != nil || status != 141 || out.String() != "0a1\n" || diag.Len() != 0 {
		t.Fatalf("got status %d error %v stdout %.80q stderr %q", status, err, &out, &diag)
	}
}
