package shell

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

func TestSeqIntegers(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"last", []string{"3"}, "1\n2\n3\n"},
		{"step", []string{"-3", "2", "4"}, "-3\n-1\n1\n3\n"},
		{"descending", []string{"3", "-2", "-2"}, "3\n1\n-1\n"},
		{"reversed", []string{"3", "1"}, ""},
		{"negative last", []string{"-1"}, ""},
		{"wrong direction", []string{"1", "-2", "3"}, ""},
		{"equal end", []string{"2", "-1", "2"}, "2\n"},
		{"escaped options", []string{"--", "-2", "1", "0"}, "-2\n-1\n0\n"},
		{"bundled options", []string{"-ws::", "-4", "2", "4"}, "-4::-2::00::02::04\n"},
		{"empty separator", []string{"-s", "", "3"}, "123\n"},
		{"last controls width", []string{"-w", "8", "2", "13"}, "08\n10\n12\n"},
		{"padded operands", []string{"-w", "+001", "003"}, "001\n002\n003\n"},
		{"signed zero", []string{"-w", "-0", "2"}, "-0\n01\n02\n"},
		{"long options", []string{"--equal-width", "--separator=:", "8", "10"}, "08:09:10\n"},
		{"large ascending", []string{"9223372036854775807", "1", "9223372036854775809"}, "9223372036854775807\n9223372036854775808\n9223372036854775809\n"},
		{"large descending", []string{"-9223372036854775807", "-1", "-9223372036854775809"}, "-9223372036854775807\n-9223372036854775808\n-9223372036854775809\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := seqCommand(t.Context(), &Call{Args: tc.args, Stdout: &out})
			if err != nil || out.String() != tc.want {
				t.Fatalf("seq %q = %q, %v; want %q", tc.args, out.String(), err, tc.want)
			}
		})
	}
}

func TestSeqUsageErrors(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "expected LAST"},
		{[]string{"1", "0", "3"}, "increment"},
		{[]string{"-.5", "3"}, "Decimal operands are unsupported"},
		{[]string{"1", "2.0"}, "Decimal operands are unsupported"},
		{[]string{"-f", "%g", "4"}, "format templates are unsupported"},
		{[]string{"--format=%g", "4"}, "format templates are unsupported"},
		{[]string{"-s"}, "requires a separator string"},
		{[]string{"-x", "4"}, "unsupported option"},
	} {
		var out bytes.Buffer
		err := seqCommand(t.Context(), &Call{Args: tc.args, Stdout: &out})
		var usage usageError
		if !errors.As(err, &usage) || !strings.Contains(err.Error(), tc.want) || out.Len() != 0 {
			t.Errorf("seq %q = output %q, error %v; want usage error mentioning %q", tc.args, out.String(), err, tc.want)
		}
	}
}

func TestSeqIntermediateLimit(t *testing.T) {
	for _, script := range []string{"seq 1000000 | cat", "echo $(seq 1000000)"} {
		engine := New()
		engine.MaxIntermediateBytes = 16
		var out, diagnostic bytes.Buffer
		code, err := engine.Run(t.Context(), syntaxWorkspace(t), script, &out, &diagnostic)
		if code != 1 || !errors.Is(err, ErrIntermediateLimit) || out.Len() != 0 {
			t.Errorf("%q: status %d, output %q, diagnostic %q, error %v", script, code, out.String(), diagnostic.String(), err)
		}
	}
}

func TestSeqStopsWritingOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var out bytes.Buffer
	writer := seqTestWriter(func(data []byte) (int, error) {
		n, err := out.Write(data)
		cancel()
		return n, err
	})
	err := seqCommand(ctx, &Call{Args: []string{"1000000"}, Stdout: writer})
	if !errors.Is(err, context.Canceled) || out.String() != "1" {
		t.Fatalf("seq wrote %q and returned %v after cancellation", out.String(), err)
	}
}

type seqTestWriter func([]byte) (int, error)

func (w seqTestWriter) Write(p []byte) (int, error) {
	return w(p)
}
