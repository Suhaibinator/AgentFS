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
