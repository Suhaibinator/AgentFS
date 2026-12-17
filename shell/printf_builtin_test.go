package shell

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

func TestPrintfBuiltin(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		want   string
		status int
	}{
		{"format reused", []string{`%s\n`, "a", "b"}, "a\nb\n", 0},
		{"newlines only", []string{`a\nb\n`}, "a\nb\n", 0},
		{"missing values", []string{`[%s|%d|%c]`}, "[|0|\x00]", 0},
		{"percent and excess args", []string{`%% \045s`, "unused"}, "% %s", 0},
		{"backslash before conversion", []string{`a\%s`, "sample"}, `a\sample`, 0},
		{"escaped operand", []string{`%b`, `\141\0142\t\000\n`}, "ab\t\x00\n", 0},
		{"stop escaped operand", []string{`[%5b] %s`, `a\cignored`, "ignored"}, "[    a", 0},
		{"literal format stop escape", []string{`\c%s`, "x"}, `\cx`, 0},
		{"integer conversions", []string{`%i/%u/%o/%x/%X`, "0x12", "-1", "010", "15", "15"}, "18/18446744073709551615/10/f/F", 0},
		{"flags and precision", []string{`%#08x|%+05d|%.0d|%#.0o|%*.*s`, "17", "2", "0", "0", "-5", "2", "abc"}, "0x000011|+0002||0|ab   ", 0},
		{"invalid number continues", []string{`%d %s`, "4oops", "next"}, "4 next", 1},
		{"dash leading format", []string{"--", "-%s", "text"}, "-text", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, diagnostics bytes.Buffer
			call := &Call{Args: tc.args, Stdout: &out, Stderr: &diagnostics}
			err := printfBuiltin(t.Context(), call)
			if err != Exit(tc.status) || out.String() != tc.want {
				t.Fatalf("printf %q wrote %q with %v, want %q with status %d", tc.args, &out, err, tc.want, tc.status)
			}
			if tc.status != 0 && !strings.Contains(diagnostics.String(), "invalid number") || tc.status == 0 && diagnostics.Len() != 0 {
				t.Fatalf("unexpected diagnostic %q", &diagnostics)
			}
		})
	}
}

func TestPrintfRejectsLargeFields(t *testing.T) {
	for _, args := range [][]string{
		{"%999999999999d", "1"},
		{"%*s", "9223372036854775807", "1"},
		{"%.*s", "-9223372036854775808", "1"},
	} {
		var out, diagnostics bytes.Buffer
		err := printfBuiltin(t.Context(), &Call{Args: args, Stdout: &out, Stderr: &diagnostics})
		if err == nil || !strings.Contains(err.Error(), "width or precision exceeds") || out.Len() != 0 {
			t.Fatalf("printf %q wrote %q with error %v", args, &out, err)
		}
	}
}

func TestPrintfRespectsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var out bytes.Buffer
	err := printfBuiltin(ctx, &Call{Args: []string{"%s", "text"}, Stdout: &out})
	if !errors.Is(err, context.Canceled) || out.Len() != 0 {
		t.Fatalf("printf wrote %q with error %v", &out, err)
	}
}

func TestPrintfBoundsReescapedUnicode(t *testing.T) {
	ws := syntaxWorkspace(t)
	ws.State.Env["LC_ALL"] = "C"
	var out, diagnostics bytes.Buffer
	input := strings.Repeat("a", maxPrintfFieldBytes-4) + `\u80`
	err := printfBuiltin(t.Context(), &Call{FS: ws, Args: []string{"%b", input}, Stdout: &out, Stderr: &diagnostics})
	if !errors.Is(err, ErrIntermediateLimit) || out.Len() != 0 {
		t.Fatalf("overflowing escape wrote %d bytes with error %v", out.Len(), err)
	}
}
