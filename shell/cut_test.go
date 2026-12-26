package shell

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestCutSelection(t *testing.T) {
	for _, tc := range []struct {
		name        string
		args        []string
		input, want string
	}{
		{"union in input order", []string{"-b", "8-,3-5,4-6,-2,3", "--output-delimiter=:"}, "abcdefghij\n", "ab:cdef:hij\n"},
		{"complement", []string{"-c2,5-6,3", "--complement", "--output-delimiter=."}, "abcdefgh", "a.d.gh\n"},
		{"byte positions", []string{"-nc1"}, "é\n\xff\n\n", "\xc3\n\xff\n\n"},
		{"huge bounds", []string{"-b1,18446744073709551614-"}, "ab", "a\n"},
		{"empty fields", []string{"-sd:", "-f1,3-", "--output-delimiter", "|"}, ":a::b:\nplain\n\nc:d\n", "||b|\nc\n"},
		{"verbatim suffix", []string{"-sd:", "-f1,3-"}, ":a::b:\nplain\n\nc:d\n", "::b:\nc\n"},
		{"no fields selected", []string{"-f1-", "--complement"}, "a\tb\nplain", "\nplain\n"},
		{"NUL fields", []string{"--delimiter=", "--fields=1,3"}, "a\x00b\x00c", "a\x00c\n"},
		{"NUL records", []string{"-zf2", "-d:"}, "a:b\nc\x00d:e", "b\nc\x00e\x00"},
		{"NUL final empty second field", []string{"-zf2", "-d:"}, "a:\x00b::\x00c:", "\x00\x00"},
		{"NUL final buffered first field", []string{"-zsf1-", "-d:"}, "a:\x00b::\x00c:", "a:\x00b::\x00c:"},
		{"newline fields", []string{"-f2,4", "-d\n", "--output-delimiter= "}, "a\nb\nc\nd\n", "b d\n"},
		{"long field", []string{"-f2"}, strings.Repeat("a", 131072) + "\tb\nc\td", "b\nd\n"},
		{"full final buffer", []string{"-c4096"}, strings.Repeat("a", 4096), "a\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := cutCommand(t.Context(), &Call{Args: tc.args, Stdin: strings.NewReader(tc.input), Stdout: &out})
			if err != nil || out.String() != tc.want {
				t.Fatalf("cut %q = %q, %v; want %q", tc.args, out.String(), err, tc.want)
			}
		})
	}
}

func TestCutLongVirtualRecords(t *testing.T) {
	ws := syntaxWorkspace(t)
	input := strings.Repeat("a\t", 65536) + "\n\nlast\tline"
	if err := ws.WriteFile(t.Context(), "long", []byte(input)); err != nil {
		t.Fatal(err)
	}
	for _, script := range []string{"cut -f1- long", "nl -ba long | cut -f2-"} {
		var out, diag bytes.Buffer
		status, err := New().Run(t.Context(), ws, script, &out, &diag)
		if err != nil || status != 0 || out.String() != input+"\n" || diag.Len() != 0 {
			t.Fatalf("%s: status=%d err=%v wrote=%d stderr=%q", script, status, err, out.Len(), &diag)
		}
	}
}

func TestCutUsage(t *testing.T) {
	for _, args := range [][]string{
		nil, {"-b"}, {"-c", ""}, {"-b0"}, {"-f-"}, {"-f2-1"}, {"-f1,,2"},
		{"-c-1-"}, {"-b18446744073709551615"}, {"-b1", "-f2"}, {"-b1", "-s"},
		{"-c1", "-d:"}, {"-d::", "-f1"}, {"-f1", "--complement=x"}, {"--unknown"},
	} {
		err := cutCommand(t.Context(), &Call{Args: args, Stdin: strings.NewReader("example"), Stdout: io.Discard})
		if _, ok := errors.AsType[usageError](err); !ok {
			t.Errorf("cut %q returned %v, want a usage error", args, err)
		}
	}
}

func TestCutStopsReading(t *testing.T) {
	in := strings.NewReader(strings.Repeat("abc\n", 100000))
	call := &Call{Args: []string{"-c1"}, Stdin: in, Stdout: failingTextWriter{}}
	if err := cutCommand(t.Context(), call); !errors.Is(err, io.ErrClosedPipe) || in.Len() == 0 {
		t.Fatalf("cut returned %v after reading %d bytes", err, in.Size()-int64(in.Len()))
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	before := in.Len()
	if err := cutCommand(ctx, call); !errors.Is(err, context.Canceled) || in.Len() != before {
		t.Fatalf("cancelled cut returned %v after reading %d bytes", err, before-in.Len())
	}
}

func TestCutBoundsExternalRecord(t *testing.T) {
	var out bytes.Buffer
	call := &Call{Args: []string{"-s", "-f1"}, Stdin: strings.NewReader(strings.Repeat("a", defaultIntermediateBytes+1)), Stdout: &out}
	if err := cutCommand(t.Context(), call); err == nil || !strings.Contains(err.Error(), "record exceeds") || out.Len() != 0 {
		t.Fatalf("oversized standard input record returned %v, wrote %d bytes", err, out.Len())
	}
}
