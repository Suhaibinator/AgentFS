package shell

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"testing"
)

func TestXargsInput(t *testing.T) {
	for _, tc := range []struct {
		name, script, input, want string
	}{
		{"default echo", "xargs", "one two\nthree", "one two three\n"},
		{"empty", "xargs echo once", "", "once\n"},
		{"skip empty", "xargs -r nosuch", " \t\n", ""},
		{"empty replacement", "xargs -I{} nosuch {}", "", ""},
		{"quoted", "xargs printf '<%s>'", "one 'two words' \"a\\b\" a\\ b a'b'c\n", "<one><two words><a\\b><a b><abc>"},
		{"single empty at EOF", "xargs -r printf '<%s>'", "''", ""},
		{"double empty at EOF", "xargs -r printf '<%s>'", "\"\"", ""},
		{"bare quote at EOF", "xargs -r printf '<%s>'", "one '", "<one>"},
		{"empty before blank", "xargs -r printf '<%s>'", "'' \"\" ", "<><>"},
		{"escaped newline", "xargs printf '<%s>'", "a\\\nb c\\", "<a\nb><c>"},
		{"fixed utility flags", "xargs -n2 -- echo -n", "a b c d e", "a bc de"},
		{"literal bytes", "xargs -0rn1 printf '<%s>'", "a b\x00\x00'\n\\\xff\x00tail", "<a b><><'\n\\\xff><tail>"},
		{"replacement", "xargs -I@ printf '<%s>' 'a@b@'", "  one two  \n\n  'three four'\n", "<aone two  bone two  ><athree fourbthree four>"},
		{"literal replacement", "xargs --null --replace printf '<%s>' '{}'", "  a b\n\x00{}", "<  a b\n><{}>"},
		{"no shell expansion", "xargs -0 printf '<%s>'", "$(echo hi)\x00*.txt\x00$PWD\x00a; echo hi", "<$(echo hi)><*.txt><$PWD><a; echo hi>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := New()
			engine.Stdin = func(string, io.Writer) io.Reader { return strings.NewReader(tc.input) }
			var out, diag bytes.Buffer
			status, err := engine.Run(t.Context(), syntaxWorkspace(t), tc.script, &out, &diag)
			if err != nil || status != 0 || out.String() != tc.want || diag.Len() != 0 {
				t.Fatalf("%q: status %d, error %v, stdout %q, stderr %q, want %q", tc.script, status, err, &out, &diag, tc.want)
			}
		})
	}
}

func TestXargsDispatch(t *testing.T) {
	for _, tc := range []struct {
		script, out, diagnostic string
		status                  int
	}{
		{"printf 'missing a.txt' | xargs -n1 cat", "alpha\n", "No such file", 123},
		{"xargs ./a.txt", "", "cannot execute virtual path", 126},
		{"xargs ./missing", "", "command not found", 127},
		{"xargs cd dir", "", "command not found", 127},
		{"xargs export X=y", "", "command not found", 127},
		{"xargs source a.txt", "", "command not found", 127},
		{"f() { echo hello; }; xargs f", "", "command not found", 127},
		{"cat() { echo override; }; echo a.txt | xargs cat", "alpha\n", "", 0},
		{"printf 'a.txt dir/a.txt' | xargs -n1 timeout 5 xargs cat", "alpha\ninner\n", "", 0},
		{"set -o pipefail; seq 1 200000 | xargs -n1 echo | head -n1", "1\n", "", 141},
		{"set -o pipefail; seq 1 200000 | xargs -n1 xargs echo | nl -ba | cut -f2- | head -n1", "1\n", "", 141},
	} {
		status, out, diag := runScript(t, syntaxWorkspace(t), tc.script)
		if status != tc.status || out != tc.out || !strings.Contains(diag, tc.diagnostic) || tc.diagnostic == "" && diag != "" {
			t.Errorf("%q: status %d, stdout %q, stderr %q", tc.script, status, out, diag)
		}
	}
}

func TestXargsRejectsUnsafeOrInvalidInput(t *testing.T) {
	for _, tc := range []struct{ args, input, diagnostic string }{
		{"-n0", "a.txt", "positive integer"},
		{"-nxyz", "a.txt", "positive integer"},
		{"-I ''", "a.txt", "nonempty value"},
		{"-P2", "a.txt", "unsupported option"},
		{"", "a.txt\x00dir/a.txt", "NUL byte in input. Use xargs -0"},
		{"", "dir/a.txt a.txt\x00other", "NUL byte in input. Use xargs -0"},
		{"", "'a.txt", "unmatched single quote"},
		{"", "\"a.txt\n", "unmatched double quote"},
	} {
		engine := New()
		engine.Stdin = func(string, io.Writer) io.Reader { return strings.NewReader(tc.input) }
		fs := syntaxWorkspace(t)
		var out, diag bytes.Buffer
		status, err := engine.Run(t.Context(), fs, "xargs "+tc.args+" rm", &out, &diag)
		if status != 1 || err != nil || out.Len() != 0 || !strings.Contains(diag.String(), tc.diagnostic) {
			t.Errorf("xargs %s with %q: status %d, error %v, stdout %q, stderr %q", tc.args, tc.input, status, err, &out, &diag)
		}
		for _, path := range []string{"a.txt", "dir/a.txt"} {
			if _, err := fs.Stat(t.Context(), path); err != nil {
				t.Fatalf("unexpected edit to %s: %v", path, err)
			}
		}
	}
}

func TestXargsChildStatusAndIsolation(t *testing.T) {
	for _, code := range []int{1, 126, 127, 141, 255} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			engine := New()
			engine.Stdin = func(string, io.Writer) io.Reader { return strings.NewReader("first second") }
			engine.Commands["probe"] = func(ctx context.Context, c *Call) error {
				input, err := io.ReadAll(c.Stdin)
				if err != nil || !c.HasStdin || len(input) != 0 || c.FS.State.Cwd != "/w" || c.Args[0] != "fixed" {
					t.Fatalf("child saw stdin %q (%v), cwd %q, args %q", input, err, c.FS.State.Cwd, c.Args)
				}
				c.FS.State.Cwd, c.Args[0] = "/w/dir", "changed"
				if err := writeText(c.Stdout, c.Args[1]); err != nil {
					return err
				}
				return Exit(code)
			}
			var out, diag bytes.Buffer
			status, err := engine.Run(t.Context(), syntaxWorkspace(t), "xargs -n1 probe fixed", &out, &diag)
			if code == 255 {
				if err != nil || status != 124 || out.String() != "first" || !strings.Contains(diag.String(), "aborting") {
					t.Fatalf("status %d, error %v, stdout %q, stderr %q", status, err, &out, &diag)
				}
			} else if err != nil || status != 123 || out.String() != "firstsecond" || diag.Len() != 0 {
				t.Fatalf("status %d, error %v, stdout %q, stderr %q", status, err, &out, &diag)
			}
		})
	}
}

func TestXargsLimits(t *testing.T) {
	for _, tc := range []struct {
		name, script, input string
		calls, status       int
	}{
		{"split at byte budget", "xargs probe", strings.Repeat("a", xargsMaxBytes/2) + " " + strings.Repeat("b", xargsMaxBytes/2), 2, 0},
		{"exact fit", "xargs probe", strings.Repeat("a", xargsMaxBytes-len("probe")-2), 1, 0},
		{"too long", "xargs probe", strings.Repeat("a", xargsMaxBytes-len("probe")-1), 0, 1},
		{"expanded too long", "xargs -I{} probe " + strings.Repeat("{}", 1000), strings.Repeat("a", 1000), 0, 1},
		{"large count", "xargs -n999999999999999999999 probe", "a b c", 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := New()
			engine.Stdin = func(string, io.Writer) io.Reader { return strings.NewReader(tc.input) }
			calls := 0
			engine.Commands["probe"] = func(context.Context, *Call) error { calls++; return nil }
			var diag bytes.Buffer
			status, err := engine.Run(t.Context(), syntaxWorkspace(t), tc.script, io.Discard, &diag)
			if err != nil || status != tc.status || calls != tc.calls || (status != 0) != strings.Contains(diag.String(), "too long") {
				t.Fatalf("status %d, calls %d, error %v, stderr %q", status, calls, err, &diag)
			}
		})
	}
	engine := New()
	engine.MaxSteps = 5
	engine.Stdin = func(string, io.Writer) io.Reader { return strings.NewReader("1 2 3 4 5 6") }
	_, err := engine.Run(t.Context(), syntaxWorkspace(t), "xargs -n1 echo", io.Discard, io.Discard)
	if !errors.Is(err, ErrExecutionLimit) {
		t.Fatalf("xargs did not charge each invocation a step: %v", err)
	}
}

func TestXargsCancellationStopsDispatch(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	engine := New()
	engine.Stdin = func(string, io.Writer) io.Reader { return strings.NewReader("one two three") }
	calls := 0
	engine.Commands["probe"] = func(context.Context, *Call) error {
		calls++
		cancel()
		return nil
	}
	_, err := engine.Run(ctx, syntaxWorkspace(t), "xargs -n1 probe", io.Discard, io.Discard)
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("xargs made %d calls and returned %v", calls, err)
	}
}
