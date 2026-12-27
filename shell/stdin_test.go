package shell

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestEngineStdinFeedsCommandsWithoutInput(t *testing.T) {
	for _, tc := range []struct {
		name, script, stdout, stderr string
	}{
		{"command at top level", `grep alpha`, "alpha\n", "[grep]"},
		{"each command reads its own", `head -n 1; cat`, "alpha\nalpha\n", "[head][cat]"},
		{"read builtin", `read -r line; echo "$line"`, "alpha\n", "[read]"},
		{"function body", `f() { cat; }; f`, "alpha\n", "[cat]"},
		{"sourced file", `echo cat >lib.sh; . ./lib.sh`, "alpha\n", "[cat]"},
		{"command substitution", `echo "got $(cat)"`, "got alpha\n", "[cat]"},
		{"first pipeline stage", `cat | grep -c alpha`, "1\n", "[cat]"},
		{"command stderr", `cat 2>/dev/null`, "alpha\n", ""},
		{"later pipeline stage", `echo piped | cat`, "piped\n", ""},
		{"here-document", "cat <<EOF\nheredoc\nEOF", "heredoc\n", ""},
		{"redirect", `cat <a.txt`, "alpha\n", ""},
		{"redirected group", `{ head -n 1; cat; } <a.txt`, "alpha\n", ""},
		{"commands that do not read", `ls a.txt; rg -l alpha`, "a.txt\na.txt\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := New()
			engine.Stdin = func(command string, stderr io.Writer) io.Reader {
				fmt.Fprintf(stderr, "[%s]", command)
				return strings.NewReader("alpha\n")
			}
			var out, diagnostic bytes.Buffer
			status, err := engine.Run(t.Context(), syntaxWorkspace(t), tc.script, &out, &diagnostic)
			if err != nil || status != 0 || out.String() != tc.stdout || diagnostic.String() != tc.stderr {
				t.Fatalf("status %d, error %v, stdout %q, stderr %q", status, err, out.String(), diagnostic.String())
			}
		})
	}
}

func TestHeadOmittedHostInput(t *testing.T) {
	// GNU head leaves the first 8 KiB consumed when a backward scan
	// finds no prefix. The read starts at the host's original offset.
	input := strings.NewReader("skip\n" + strings.Repeat("x", 9000))
	if _, err := input.Seek(5, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	engine := New()
	engine.Stdin = func(string, io.Writer) io.Reader { return input }
	var out, diag bytes.Buffer
	status, err := engine.Run(t.Context(), syntaxWorkspace(t), "head -n -1; wc -c", &out, &diag)
	if err != nil || status != 0 || out.String() != "808\n" || diag.Len() != 0 {
		t.Fatalf("status %d, error %v, stdout %q, stderr %q", status, err, out.String(), diag.String())
	}
}

func TestEngineStdinOffsets(t *testing.T) {
	const header = "==> standard input <==\n"
	for _, tc := range []struct {
		name, script, want, calls string
		stream                    bool
	}{
		{"seekable", "head -n1 - -; cat", header + "one\n\n" + header + "two\nthree\n", "[head][cat]", false},
		{"stream", "head -n1 - -; cat", header + "one\n\n" + header, "[head][cat]", true},
		{"seekable omitted lines", "head -n -2; echo end; cat", "one\nend\ntwo\nthree\n", "[head][cat]", false},
		{"stream omitted lines", "head -n -2; echo end; cat", "one\nend\n", "[head][cat]", true},
		{"seekable grep", "grep -m1 one; cat", "one\ntwo\nthree\n", "[grep][cat]", false},
		{"stream grep", "grep -m1 one; cat", "one\n", "[grep][cat]", true},
		{"no read", "head -n0 - -; tail -n0 - -; cat", header + "\n" + header + "one\ntwo\nthree\n", "[cat]", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A host can supply the same partially consumed input to several
			// commands, just like an inherited file descriptor.
			file := strings.NewReader("skip\none\ntwo\nthree\n")
			if _, err := file.Seek(5, io.SeekStart); err != nil {
				t.Fatal(err)
			}
			var input io.Reader = file
			if tc.stream {
				input = io.LimitReader(file, int64(file.Len()))
			}
			engine := New()
			engine.Stdin = func(command string, stderr io.Writer) io.Reader {
				fmt.Fprintf(stderr, "[%s]", command)
				return input
			}
			var out, diagnostic bytes.Buffer
			status, err := engine.Run(t.Context(), syntaxWorkspace(t), tc.script, &out, &diagnostic)
			if err != nil || status != 0 || out.String() != tc.want || diagnostic.String() != tc.calls {
				t.Fatalf("status %d, error %v, stdout %q, stderr %q", status, err, out.String(), diagnostic.String())
			}
		})
	}
}
