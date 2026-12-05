package shell

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/vfs"
)

func TestGrepOnlyMatchingPositions(t *testing.T) {
	for _, test := range []struct {
		name             string
		args             []string
		input, out, diag string
		status           int
	}{
		{"longest", []string{"-oE", "a|aa"}, "aaa", "aa\na\n", "", 0},
		{"alternation at a word edge", []string{"-owE", "ab-|ab"}, "ab-c ab- ab ab_c", "ab\nab-\nab\n", "", 0},
		{"adjacent punctuation", []string{"-owF", "@"}, "@@@ @. @x x@ a@a", "@\n@\n@\n@\n", "", 0},
		{"only empty whole word", []string{"-ow", "x*"}, " \n", "", "", 0},
		{"no empty whole word", []string{"-ow", "x*"}, "ax\n", "", "", 1},
		{"anchor after first match", []string{"-oE", "^a|b"}, "aaa b", "a\nb\n", "", 0},
		{"explicit word assertions", []string{"-oE", `\<ab\>`}, "ab,ab ab_x", "ab\nab\n", "", 0},
		{"case ignores preserving bytes", []string{"-oFi", "é"}, "é É", "é\nÉ\n", "", 0},
		{"binary", []string{"-o", "a"}, "ab\x00a\n", "", "grep: (standard input): binary file matches\n", 0},
		{"binary invert", []string{"-ov", "a"}, "ab\x00b\n", "", "grep: (standard input): binary file matches\n", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			var out, diag bytes.Buffer
			call := &Call{Args: test.args, Stdin: strings.NewReader(test.input), Stdout: &out, Stderr: &diag}
			err := grepCommand(t.Context(), call)
			if !errors.Is(err, Exit(test.status)) || out.String() != test.out || diag.String() != test.diag {
				t.Fatalf("grep %v: error %v, stdout %q, stderr %q; want status %d, stdout %q, stderr %q",
					test.args, err, out.String(), diag.String(), test.status, test.out, test.diag)
			}
		})
	}
}

func TestGrepOnlyMatchingByteLocale(t *testing.T) {
	state := vfs.NewState()
	state.Env["LC_ALL"] = "C"
	filesystem, err := vfs.Open(state, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out, diag bytes.Buffer
	call := &Call{FS: filesystem, Args: []string{"-o", "."}, Stdin: strings.NewReader("é\n"), Stdout: &out, Stderr: &diag}
	if err := grepCommand(t.Context(), call); err != nil || out.String() != "\xc3\n\xa9\n" || diag.Len() != 0 {
		t.Fatalf("error %v, stdout %q, stderr %q", err, out.String(), diag.String())
	}
}
