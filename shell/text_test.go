package shell

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

type searchCountingProvider struct {
	scm.Provider
	prepared [][2]string
}

func (p *searchCountingProvider) PrepareSearch(_ context.Context, repo, commit string) error {
	p.prepared = append(p.prepared, [2]string{repo, commit})
	return nil
}

func TestRecursiveSearchPreparesOnlyVisitedRepository(t *testing.T) {
	ctx := context.Background()
	memory := scm.NewMemory()
	pinned, err := memory.Seed("project", "main", map[string][]byte{
		"dir/keep.txt":   []byte("match base\n"),
		"dir/dirty.txt":  []byte("match stale\n"),
		"dir/remove.txt": []byte("match deleted\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	provider := &searchCountingProvider{Provider: memory}
	denied := false
	cached := scm.NewCache(provider, 1<<20, func(context.Context, string) error {
		if denied {
			return fs.ErrPermission
		}
		return nil
	})
	state := vfs.NewState()
	state.Mounts["/project"] = vfs.Mount{Provider: "test", Repository: "project", Commit: pinned}
	state.Mounts["/.other"] = vfs.Mount{Provider: "test", Repository: "unrelated", Commit: pinned}
	workspace, err := vfs.Open(state, map[string]scm.Provider{"test": cached})
	if err != nil {
		t.Fatal(err)
	}
	engine := New()
	run := func(script string, wantStatus int, want string) string {
		t.Helper()
		var out, diagnostic bytes.Buffer
		status, err := engine.Run(ctx, workspace, script, &out, &diagnostic)
		if err != nil || status != wantStatus || out.String() != want || wantStatus == 0 && diagnostic.Len() != 0 {
			t.Fatalf("Run(%q) = status %d, error %v, stdout %q, stderr %q", script, status, err, out.String(), diagnostic.String())
		}
		return diagnostic.String()
	}
	run("mkdir /scratch; echo match > /scratch/note; echo 'match dirty' > /project/dir/dirty.txt; rm /project/dir/remove.txt", 0, "")
	run("cat /project/dir/keep.txt; rg match /scratch; rg -q match /project; rg match /project/dir/keep.txt", 0,
		"match base\n/scratch/note:match\nmatch base\n")
	if len(provider.prepared) != 0 {
		t.Fatalf("preparation during targeted reads = %v", provider.prepared)
	}
	run("rg match / /project/dir", 0, "/project/dir/dirty.txt:match dirty\n/project/dir/keep.txt:match base\n/scratch/note:match\n/project/dir/dirty.txt:match dirty\n/project/dir/keep.txt:match base\n")
	run("grep -r match /project/dir", 0, "/project/dir/dirty.txt:match dirty\n/project/dir/keep.txt:match base\n")
	denied = true
	if got := run("grep -r match /project", 2, ""); got != "grep: /project: Permission denied\n" {
		t.Fatalf("expected authorization failure, stderr %q", got)
	}
	if want := [][2]string{{"project", pinned}, {"project", pinned}}; !slices.Equal(provider.prepared, want) {
		t.Fatalf("preparation calls = %v, want %v", provider.prepared, want)
	}
}

func TestTextCommands(t *testing.T) {
	ctx := context.Background()
	filesystem, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := filesystem.Mkdir(ctx, "/docs/sub", true); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"/docs/notes.txt": "\nSpecial note\ntext not ending with a newline",
		"/docs/.private":  "Special hidden note\n",
		"/docs/sub/log":   "Special child\n",
	} {
		if err := filesystem.WriteFile(ctx, name, []byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := filesystem.Chdir(ctx, "/docs"); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		command string
		args    []string
		stdin   string
		want    string
		exit    int
	}{
		{command: "cat", args: []string{"notes.txt", "-"}, stdin: "!", want: "\nSpecial note\ntext not ending with a newline!"},
		{command: "cat", args: []string{"-nn"}, stdin: "one\ntwo", want: "     1\tone\n     2\ttwo"},
		{command: "cat", args: []string{"-n", "notes.txt", "-"}, stdin: "!\nend", want: "     1\t\n     2\tSpecial note\n     3\ttext not ending with a newline!\n     4\tend"},
		{command: "cat", args: []string{"missing", "sub/log"}, want: "Special child\n", exit: 1},
		{command: "head", args: []string{"-1", "missing", "sub/log"}, want: "==> sub/log <==\nSpecial child\n", exit: 1},
		{command: "head", args: []string{"-20"}, stdin: strings.Repeat("line\n", 21), want: strings.Repeat("line\n", 20)},
		{command: "head", args: []string{"-n", "+1"}, stdin: "one\ntwo", want: "one\n"},
		{command: "tail", args: []string{"-n", "2", "notes.txt"}, want: "Special note\ntext not ending with a newline"},
		{command: "tail", args: []string{"--lines=+2", "notes.txt"}, want: "Special note\ntext not ending with a newline"},
		{command: "tail", args: []string{"-n", "+0"}, stdin: "one\ntwo", want: "one\ntwo"},
		{command: "tail", args: []string{"-n", "-1"}, stdin: "one\ntwo", want: "two"},
		// GNU tail rejects the obsolete -1 form with multiple files before
		// opening any operand. Use -n1 to exercise continuation after ENOENT.
		{command: "tail", args: []string{"-n1", "missing", "sub/log"}, want: "==> sub/log <==\nSpecial child\n", exit: 1},
		{command: "grep", args: []string{"-in", "special"}, stdin: "a\nSpecial\n", want: "2:Special\n"},
		{command: "grep", args: []string{"a+b", "-n"}, stdin: "aaab\na+b\n", want: "2:a+b\n"},
		{command: "grep", args: []string{`a^b$`}, stdin: "a^b\nab\na^bc\n", want: "a^b\n"},
		{command: "grep", args: []string{`^\+\+`}, stdin: "+abc\na+\n++abc\n", want: "+abc\n++abc\n"},
		{command: "grep", args: []string{`[][:alpha:]()]\+`}, stdin: "]\n123\nabc\n(\n", want: "]\nabc\n(\n"},
		{command: "grep", args: []string{"-E", "a+b"}, stdin: "aaab\na+b\n", want: "aaab\n"},
		{command: "grep", args: []string{"-Fw", "@"}, stdin: "@\nx@\n@x\n @ \n", want: "@\n @ \n"},
		{command: "grep", args: []string{"-e", "one\ntwo"}, stdin: "two\nthree\none\n", want: "two\none\n"},
		{command: "grep", args: []string{"-l", "Special", "missing", "notes.txt"}, want: "notes.txt\n", exit: 2},
		{command: "grep", args: []string{"-r", "Special", "./sub/"}, want: "./sub/log:Special child\n"},
		{command: "grep", args: []string{"unmatched"}, stdin: "a\nSpecial\n", exit: 1},
		{command: "grep", args: []string{"-qc", "unmatched"}, stdin: "a\nSpecial\n", exit: 1},
		{command: "grep", args: []string{"-Fc", "unmatched"}, stdin: "a\nSpecial\n", want: "0\n", exit: 1},
		{command: "grep", args: []string{"-Fon", "é"}, stdin: "a\nété", want: "2:é\n2:é\n"},
		{command: "grep", args: []string{"["}, exit: 2},
		{command: "rg", args: []string{"-n", "Special", "."}, want: "./notes.txt:2:Special note\n./sub/log:1:Special child\n"},
		{command: "rg", args: []string{"-n", "Special"}, want: "notes.txt:2:Special note\nsub/log:1:Special child\n"},
		{command: "rg", args: []string{"-n", "Special"}, stdin: "Special\n", want: "1:Special\n"},
		{command: "rg", args: []string{"Special", "-l"}, stdin: "Special\n", want: "<stdin>\n"},
		{command: "rg", args: []string{"-cl", "Special"}, stdin: "Special\n", want: "<stdin>\n"},
		{command: "rg", args: []string{"-lc", "Special"}, stdin: "Special\n", want: "1\n"},
		{command: "rg", args: []string{"-In", "Special", "."}, want: "2:Special note\n1:Special child\n"},
		{command: "rg", args: []string{"-Fc", "missing"}, exit: 1},
		{command: "rg", args: []string{"-Fc", "child"}, want: "sub/log:1\n"},
		{command: "rg", args: []string{"-Fv", "missing"}, stdin: "keep", want: "keep\n"},
		{command: "rg", args: []string{"-Fi", "A"}, stdin: "a\n", want: "a\n"},
		{command: "rg", args: []string{"-F", "-e", "a", "-e", "b"}, stdin: "b\n", want: "b\n"},
		// Malformed bytes only become U+FFFD when a decoder replaces them.
		{command: "rg", args: []string{"-F", "\ufffd"}, stdin: "a\xffb", exit: 1},
		{command: "rg", args: []string{"-F", "\ufffd"}, stdin: "a\xffb\na\ufffdb", want: "a\ufffdb\n"},
		{command: "rg", args: []string{"-Eutf-8", "-F", "\ufffd"}, stdin: "a\xffb", want: "a\ufffdb\n"},
		{command: "rg", args: []string{"--no-unicode", "\\xFF"}, stdin: "a\xffb", want: "a\xffb\n"},
		{command: "rg", args: []string{"-F", ""}, stdin: "\nabc", want: "\nabc\n"},
		{command: "rg", args: []string{"-Fc", "a"}, stdin: "a\x00a\n", want: "2\n"},
		{command: "wc", args: []string{"-l"}, stdin: strings.Repeat("text", 10_000) + "\nlast", want: "1\n"},
		{command: "wc", args: []string{"-l", "missing", "sub/log"}, want: " 1 sub/log\n 1 total\n", exit: 1},
		{command: "wc", args: []string{"-lwmc"}, stdin: "tête à\n deux", want: "      1       3      12      14\n"},
		{command: "sort", args: []string{"-nru"}, stdin: "2\n10\n2\n", want: "10\n2\n"},
		{command: "sort", args: []string{"-nu"}, stdin: "9007199254740993\n1z\n01a\n2e3\n+1\n9007199254740992\n", want: "+1\n1z\n2e3\n9007199254740992\n9007199254740993\n"},
		{command: "uniq", args: []string{"-c"}, stdin: "a\na\nb\na", want: "      2 a\n      1 b\n      1 a\n"},
		{command: "echo", args: []string{"don't", "expand"}, want: "don't expand\n"},
		{command: "true"},
		{command: "false", exit: 1},
	} {
		t.Run(test.command+"/"+strings.Join(test.args, " "), func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			call := &Call{
				FS: filesystem, Args: test.args, Stdin: strings.NewReader(test.stdin),
				Stdout: &stdout, Stderr: &stderr, HasStdin: test.stdin != "",
			}
			err := textCommands()[test.command](ctx, call)
			if test.exit == 0 && err != nil {
				t.Fatalf("unexpected failure: %v (%s)", err, stderr.String())
			}
			if test.exit != 0 && !errors.Is(err, Exit(test.exit)) {
				t.Fatalf("error = %v, want %v", err, Exit(test.exit))
			}
			if got := stdout.String(); got != test.want {
				t.Errorf("output = %q, want %q", got, test.want)
			}
		})
	}
}

type cancelSearchInput struct{ cancel context.CancelFunc }

func (r cancelSearchInput) Read(p []byte) (int, error) {
	r.cancel()
	return copy(p, "other\n"), io.EOF
}

func TestRipgrepMissingLiteralPreservesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	call := &Call{
		Args: []string{"-F", "needle"}, Stdin: cancelSearchInput{cancel}, HasStdin: true,
		Stdout: io.Discard, Stderr: io.Discard,
	}
	if err := rgCommand(ctx, call); !errors.Is(err, context.Canceled) {
		t.Fatalf("rg error = %v, want cancellation", err)
	}
}

func TestTextSearchPreservesWriteError(t *testing.T) {
	call := &Call{
		Args: []string{"pattern"}, Stdin: strings.NewReader("pattern"),
		Stdout: failingTextWriter{}, Stderr: io.Discard,
	}
	if err := grepCommand(context.Background(), call); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("error = %v, want a closed pipe", err)
	}
}

func TestRipgrepPatternLiterals(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
		want string
		exit int
	}{
		{name: "escaped newline", args: []string{"-e", `\n`}, exit: 2},
		{name: "hex newline", args: []string{"-e", `\x0A`}, exit: 2},
		{name: "braced hex newline", args: []string{"-e", `\x{a}`}, exit: 2},
		{name: "short unicode newline", args: []string{"-e", `\u000A`}, exit: 2},
		{name: "long unicode newline", args: []string{"-e", `\U0000000a`}, exit: 2},
		{name: "braced unicode newline", args: []string{"-e", `\u{a}`}, exit: 2},
		{name: "actual newline", args: []string{"-e", "a\na"}, exit: 2},
		{name: "fixed actual newline", args: []string{"-F", "-e", "a\na"}, exit: 2},
		{name: "fixed textual escape", args: []string{"-F", "-e", `\x0A`}, want: "\\x0A\n"},
		{name: "escaped backslash", args: []string{"-e", `\\x0A`}, want: "\\x0A\n"},
		{name: "hex literal", args: []string{"-e", `\x61`}, want: "a\n"},
		{name: "unicode literal", args: []string{"-e", `\u0061`}, want: "a\n"},
		{name: "singleton newline class", args: []string{"-ie", `[\n]`}, exit: 2},
		{name: "mixed class", args: []string{"-ex[a\x0A]"}, exit: 1},
		{name: "whole-line mixed class", args: []string{"-xe", `[a\x0A]`}, want: "a\n"},
		{name: "negative class", args: []string{"-xe", `[^\n]`}, want: "a\n"},
		{name: "range contains newline", args: []string{"-e", `[\x09-\x0b]`}, exit: 1},
		{name: "whitespace shorthand", args: []string{"-e", `\s`}, exit: 1},
		{name: "alternation", args: []string{"-e", `\x0A|a`}, want: "a\n"},
		{name: "multiple expressions", args: []string{"-e", `\x0A`, "--regexp=a"}, want: "a\n"},
		{name: "newline in alternative", args: []string{"-e", `a\n|b`}, exit: 2},
		{name: "zero repetitions", args: []string{"-x", "-e", `a(?:\n){0}`}, want: "a\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			call := &Call{Args: test.args, Stdin: strings.NewReader("a\n\\x0A\n"), HasStdin: true, Stdout: &stdout, Stderr: &stderr}
			if err := rgCommand(context.Background(), call); err != Exit(test.exit) || stdout.String() != test.want {
				t.Fatalf("rg %q stdout = %q, stderr = %q, error = %v, want %q and status %d", test.args, stdout.String(), stderr.String(), err, test.want, test.exit)
			}
			if test.exit == 2 && !strings.Contains(stderr.String(), "--multiline") {
				t.Fatalf("rg %q has no alternative in its diagnostic: %q", test.args, stderr.String())
			}
		})
	}
}

func TestRipgrepHelpUsesSupportedFlags(t *testing.T) {
	for _, flag := range []string{"-h", "--help", "-nh"} {
		var stdout, stderr bytes.Buffer
		call := &Call{Args: []string{flag}, Stdout: &stdout, Stderr: &stderr}
		if err := rgCommand(context.Background(), call); err != nil || stderr.Len() != 0 || !strings.Contains(stdout.String(), "-I, --no-filename") {
			t.Errorf("rg %s stdout = %q, stderr = %q, error = %v", flag, stdout.String(), stderr.String(), err)
		}
	}
}

func TestRipgrepSearchUsageErrors(t *testing.T) {
	for _, test := range []struct {
		args []string
		hint string
	}{
		{[]string{"--not-an-option", "a"}, "unrecognized flag"},
		{[]string{"-e", `\141`}, "backreferences are not supported"},
		{[]string{"-e", `\Qa\E`}, "unrecognized escape sequence"},
		{[]string{"-e", "["}, "unclosed character class"},
	} {
		var stdout, stderr bytes.Buffer
		call := &Call{Args: test.args, Stdin: strings.NewReader("a\n"), HasStdin: true, Stdout: &stdout, Stderr: &stderr}
		if err := rgCommand(context.Background(), call); err != Exit(2) || stdout.Len() != 0 || !strings.Contains(stderr.String(), test.hint) {
			t.Errorf("rg %q stdout = %q, stderr = %q, error = %v, want status 2 and %q hint", test.args, stdout.String(), stderr.String(), err, test.hint)
		}
	}
}

func TestRipgrepBoundsPatternTranslation(t *testing.T) {
	if _, err := (&textSearch{}).ripgrepPattern([]string{strings.Repeat(`[\W]`, 10_000)}); err != ripgrepPatternTooLarge {
		t.Fatalf("expanding many Unicode complements returns %v, want the pattern limit error", err)
	}
	if _, err := (&textSearch{}).ripgrepPattern([]string{strings.Repeat("[", 100_000)}); err != ripgrepPatternTooLarge {
		t.Fatalf("repeated opening brackets return %v, want a nested class diagnostic", err)
	}
}

func TestGrepSearchUsageErrors(t *testing.T) {
	for _, test := range []struct {
		args []string
		hint string
	}{
		{[]string{"-e", `\141`}, "Invalid back reference"},
		{[]string{"-Ee", `a\1`}, "Invalid back reference"},
	} {
		var stdout, stderr bytes.Buffer
		call := &Call{Args: test.args, Stdin: strings.NewReader("a\n"), HasStdin: true, Stdout: &stdout, Stderr: &stderr}
		if err := grepCommand(context.Background(), call); err != Exit(2) || stdout.Len() != 0 || !strings.Contains(stderr.String(), test.hint) {
			t.Errorf("grep %q stdout = %q, stderr = %q, error = %v, want status 2 and %q hint", test.args, stdout.String(), stderr.String(), err, test.hint)
		}
	}
}

type failingTextWriter struct{}

func (failingTextWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

type failedRead struct {
	scm.Provider
	err error
}

func (p failedRead) ReadFile(ctx context.Context, repo, commit, name string) ([]byte, error) {
	if name == "broken" {
		return nil, p.err
	}
	return p.Provider.ReadFile(ctx, repo, commit, name)
}

func TestReadFailuresRemainVisibleOnlyToHost(t *testing.T) {
	memory := scm.NewMemory()
	pin, err := memory.Seed("repo", "main", map[string][]byte{"broken": []byte("private"), "valid": []byte("match\n")})
	if err != nil {
		t.Fatal(err)
	}
	state := vfs.NewState()
	state.Mounts["/work"] = vfs.Mount{Provider: "test", Repository: "repo", Commit: pin}
	state.Cwd = "/work"
	cause := errors.New("github: failed /var/cache/agentfs/secret")
	ws, err := vfs.Open(state, map[string]scm.Provider{"test": failedRead{memory, cause}})
	if err != nil {
		t.Fatal(err)
	}
	var reported error
	ctx := vfs.WithReadErrorHandler(t.Context(), func(err error) { reported = err })
	for _, c := range []struct {
		script    string
		status    int
		out, diag string
	}{
		{"rg match .", 2, "./valid:match\n", "rg: ./broken: Input/output error (os error 5)\n"},
		{"grep -r absent .", 2, "", "grep: ./broken: Input/output error\n"},
		{"rg --no-messages absent .", 2, "", ""},
		{"grep -rs absent .", 2, "", ""},
		{"cat broken", 1, "", "cat: broken: Input/output error\n"},
		{"cat <broken", 1, "", "bash: line 1: broken: Input/output error\n"},
	} {
		reported = nil
		var out, diag bytes.Buffer
		status, err := New().Run(ctx, ws, c.script, &out, &diag)
		if err != nil || status != c.status || out.String() != c.out || diag.String() != c.diag || reported != cause {
			t.Errorf("%s: status %d, err %v, stdout %q, stderr %q, host %v", c.script, status, err, out.String(), diag.String(), reported)
		}
	}
}

func TestRipgrepBoundsReplacement(t *testing.T) {
	m, err := compileLineRegexpMode("(.+)", unicodeWordRune, false, false, true)
	if err != nil {
		t.Fatal(err)
	}
	o := textSearch{replacement: m.replacement(strings.Repeat("$1", 1025))}
	got, _, err := o.replaceMatches(t.Context(), m, strings.Repeat("a", defaultIntermediateBytes/1024), false, true)
	if !errors.Is(err, errReplacementLimit) || len(got) != 0 {
		t.Fatalf("oversized replacement: %d bytes, %v", len(got), err)
	}
}
