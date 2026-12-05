package shell

import (
	"bytes"
	"errors"
	"io/fs"
	"strings"
	"testing"
)

func TestShellPredicates(t *testing.T) {
	workspace := syntaxWorkspace(t)
	if err := workspace.WriteLink(t.Context(), "alias", []byte("dir"), fs.ModeSymlink|0777); err != nil {
		t.Fatal(err)
	}
	if err := workspace.WriteFileMode(t.Context(), "tool", nil, 0500); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		builtin    Command
		args       []string
		status     int
		diagnostic string
	}{
		{"no operands", testBuiltin, nil, 1, ""},
		{"literal operator", testBuiltin, []string{"-z"}, 0, ""},
		{"negated unary", testBuiltin, []string{"!", "-n", ""}, 0, ""},
		{"bracket equality", bracketBuiltin, []string{"2", "=", "2", "]"}, 0, ""},
		{"bracket false", bracketBuiltin, []string{"3", "=", "2", "]"}, 1, ""},
		{"bracket syntax", bracketBuiltin, []string{"3", "=", "2"}, 2, "missing closing ]"},
		{"binary before negation", testBuiltin, []string{"!", "=", "!"}, 0, ""},
		{"numeric value", testBuiltin, []string{"-5", "-lt", " +02 "}, 0, ""},
		{"numeric syntax", testBuiltin, []string{"one", "-eq", "1"}, 2, "expected an integer"},
		{"operator syntax", testBuiltin, []string{"file", "-nt", "other"}, 2, "unsupported binary operator"},
		{"directory", testBuiltin, []string{"-d", "dir"}, 0, ""},
		{"regular file", testBuiltin, []string{"-f", "a.txt"}, 0, ""},
		{"virtual permission bits", testBuiltin, []string{"-w", "tool"}, 1, ""},
		{"executable file", testBuiltin, []string{"-x", "tool"}, 0, ""},
		{"nonempty file", testBuiltin, []string{"-s", "a.txt"}, 0, ""},
		{"empty file", testBuiltin, []string{"-s", "tool"}, 1, ""},
		{"no virtual host file", testBuiltin, []string{"-e", "/etc/passwd"}, 1, ""},
		{"virtual null device", testBuiltin, []string{"-c", "/dev/null"}, 0, ""},
		{"inspect symbolic link", testBuiltin, []string{"-L", "alias"}, 0, ""},
		{"no target lookup", testBuiltin, []string{"-d", "alias"}, 1, ""},
		{"no link traversal", testBuiltin, []string{"-e", "alias/a.txt"}, 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			err := tc.builtin(t.Context(), &Call{FS: workspace, Args: tc.args, Stderr: &stderr})
			var exit exitError
			if (err != nil && !errors.As(err, &exit)) || int(exit) != tc.status || !strings.Contains(stderr.String(), tc.diagnostic) || tc.diagnostic == "" && stderr.Len() != 0 {
				t.Fatalf("got status %d, error %v, stderr %q, want status %d and diagnostic %q", exit, err, stderr.String(), tc.status, tc.diagnostic)
			}
		})
	}
}
