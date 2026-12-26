package shell

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"slices"
	"strings"
	"testing"
)

func TestDiffEdits(t *testing.T) {
	for _, tc := range []struct {
		name, before, after string
		want                []gitEdit
	}{
		{"empty", "", "", nil},
		{"identical", "a\nb", "a\nb", nil},
		{"append", "a\n", "a\nb\nc", []gitEdit{{1, 1, 1, 3}}},
		{"prepend", "a\n", "b\na\n", []gitEdit{{0, 0, 0, 1}}},
		{"grouped", "a\nb\nc\nd\ne\nf\n", "a\nx\nd\ny\nz\nf\n", []gitEdit{{1, 3, 1, 2}, {4, 5, 3, 5}}},
		{"newline counts", "a\nb\n", "a\nb", []gitEdit{{1, 2, 1, 2}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			edits, err := diffEdits(t.Context(), gitLines([]byte(tc.before)), gitLines([]byte(tc.after)))
			if err != nil || !slices.Equal(edits, tc.want) {
				t.Errorf("edits = %v, %v; want %v", edits, err, tc.want)
			}
		})
	}
}

func TestUnifiedDiffFormats(t *testing.T) {
	const before = "func f() {\n1\n2\n3\n4\n5\n6\n7\n8\n"
	const after = "func f() {\na\n2\n3\n4\n5\n6\n7\nb\n"
	for _, tc := range []struct {
		format diffFormat
		lines  int
		want   string
	}{
		{diffUnified, 0, "@@ -2 +2 @@\n-1\n+a\n@@ -9 +9 @@\n-8\n+b\n"},
		{diffGit, 0, "@@ -2 +2 @@ func f() {\n-1\n+a\n@@ -9 +9 @@ func f() {\n-8\n+b\n"},
		{diffGo, 0, "@@ -2,1 +2,1 @@\n-1\n+a\n@@ -9,1 +9,1 @@\n-8\n+b\n"},
		{diffGo, 3, "@@ -1,5 +1,5 @@\n func f() {\n-1\n+a\n 2\n 3\n 4\n@@ -6,4 +6,4 @@\n 5\n 6\n 7\n-8\n+b\n"},
		{diffUnified, math.MaxInt, "@@ -1,9 +1,9 @@\n func f() {\n-1\n+a\n 2\n 3\n 4\n 5\n 6\n 7\n-8\n+b\n"},
	} {
		var out bytes.Buffer
		err := printUnifiedDiff(t.Context(), &out, []byte(before), []byte(after), tc.lines, tc.format)
		if err != nil || out.String() != tc.want {
			t.Errorf("format %v, context %d: got %q, %v; want %q", tc.format, tc.lines, out.String(), err, tc.want)
		}
	}
}

func TestUnifiedDiffStopsOnWriteErrorOrCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	for _, failure := range []error{ErrBrokenPipe, io.ErrShortWrite, context.Canceled} {
		writes := 0
		out := seqTestWriter(func(p []byte) (int, error) {
			writes++
			if writes == 2 {
				switch failure {
				case context.Canceled:
					cancel()
				case io.ErrShortWrite:
					return len(p) - 1, nil
				default:
					return 0, failure
				}
			}
			return len(p), nil
		})
		err := printUnifiedDiff(ctx, out, []byte("a\n"), []byte("b\n"), 3, diffUnified)
		if !errors.Is(err, failure) || writes != 2 {
			t.Fatalf("got %v after %d writes; want %v after 2", err, writes, failure)
		}
	}
}

func TestDiffLongLines(t *testing.T) {
	long := strings.Repeat("wide", 1<<16)
	lines := []string{"one\n", long + "\n", long}
	var out bytes.Buffer
	writer := seqTestWriter(func(p []byte) (int, error) {
		if len(p) > 32<<10 {
			t.Fatalf("oversized write of %d bytes", len(p))
		}
		return out.Write(p)
	})
	if err := printDiffLines(t.Context(), writer, "> ", lines); err != nil {
		t.Fatal(err)
	}
	want := "> one\n> " + long + "\n> " + long + "\n\\ No newline at end of file\n"
	if out.String() != want {
		t.Fatalf("long line output mismatch (%d bytes, want %d)", out.Len(), len(want))
	}
	for _, line := range []string{long, "unterminated", "last\n"} {
		ctx, cancel := context.WithCancel(t.Context())
		writes := 0
		writer := seqTestWriter(func(p []byte) (int, error) {
			writes++
			cancel()
			return len(p), nil
		})
		err := printDiffLines(ctx, writer, "+", []string{line})
		cancel()
		if !errors.Is(err, context.Canceled) || writes != 1 {
			t.Fatalf("line length %d: got %v after %d writes", len(line), err, writes)
		}
	}
}
