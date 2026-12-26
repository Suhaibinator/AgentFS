package shell

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestNLNumbering(t *testing.T) {
	for _, tc := range []struct {
		name        string
		args        []string
		input, want string
	}{
		{"defaults", nil, "one\n\n  \nlast", "     1\tone\n       \n     2\t  \n     3\tlast\n"},
		{"signed zero padding", []string{"-ba", "-w4", "-nrz", "-v-2", "-i2", "-s: "}, "a\n\nb", "-002: a\n0000: \n0002: b\n"},
		{"left alignment", []string{"-nln", "-s|", "-w2", "-v123", "-i-124"}, "a\nb\nc\n", "123|a\n-1|b\n-125|c\n"},
		{"blank groups", []string{"-ba", "-l2", "-w1", "-s."}, "\n\n\na\n\n\n", "  \n1.\n  \n2.a\n  \n3.\n"},
		{"number matches", []string{"-bp^func[[:space:]]", "-w2", "-s: "}, "func f()\n// func\nfunc g()", " 1: func f()\n    // func\n 2: func g()\n"},
		{"logical sections", []string{"-w1", "-s:"}, "a\n\\:\\:\\:\ntitle\n\\:\\:\nb\n\\:\nend", "1:a\n\n  title\n\n1:b\n\n  end\n"},
		{"custom sections", []string{"-d=", "-p", "-ha", "-fa", "-bn", "-w1", "-s:"}, "=:=:=:\nh\n=:=:\nb\n=:\nf", "\n1:h\n\n  b\n\n2:f\n"},
		{"no sections", []string{"-d", "", "-s", "", "-w2"}, "\\:\n\\:\\:\n", " 1\\:\n 2\\:\\:\n"},
		{"long line", []string{"-w1"}, strings.Repeat("a", 131072), "1\t" + strings.Repeat("a", 131072) + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := nlCommand(t.Context(), &Call{Args: tc.args, Stdin: strings.NewReader(tc.input), Stdout: &out})
			if err != nil || out.String() != tc.want {
				t.Fatalf("nl %q = %q, %v; want %q", tc.args, out.String(), err, tc.want)
			}
		})
	}
}

func TestNLUsage(t *testing.T) {
	for _, args := range [][]string{
		{"-b"}, {"-bx"}, {"-bp["}, {"-l-1"}, {"-nright"}, {"-i1.5"}, {"-w0"},
		{"-w1048577"}, {"-v9223372036854775808"}, {"--no-renumber=yes"}, {"--unknown"},
	} {
		err := nlCommand(t.Context(), &Call{Args: args, Stdin: strings.NewReader("a"), Stdout: io.Discard})
		if _, ok := errors.AsType[usageError](err); !ok {
			t.Errorf("nl %q returned %v, want a usage error", args, err)
		}
	}
}

func TestNLOverflow(t *testing.T) {
	for _, tc := range []struct{ first, step string }{
		{"9223372036854775807", "1"}, {"-9223372036854775808", "-1"},
	} {
		var out bytes.Buffer
		call := &Call{Args: []string{"-v", tc.first, "-i", tc.step}, Stdin: strings.NewReader("a\n\nb\n"), Stdout: &out}
		err := nlCommand(t.Context(), call)
		if err == nil || err.Error() != "line number overflow" || out.String() != tc.first+"\ta\n       \n" {
			t.Fatalf("nl %q returned %v with output %q", call.Args, err, out.String())
		}
	}
}

func TestNLStopsOnWriteFailure(t *testing.T) {
	in := strings.NewReader(strings.Repeat("abc\n", 100000))
	err := nlCommand(t.Context(), &Call{Stdin: in, Stdout: failingTextWriter{}})
	if !errors.Is(err, io.ErrClosedPipe) || in.Len() == 0 {
		t.Fatalf("nl returned %v after reading %d bytes", err, in.Size()-int64(in.Len()))
	}
}
