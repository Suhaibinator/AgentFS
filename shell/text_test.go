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
	if got := run("grep -r match /project", 2, ""); !strings.Contains(got, fs.ErrPermission.Error()) {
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
		{command: "tail", args: []string{"-1", "missing", "sub/log"}, want: "==> sub/log <==\nSpecial child\n", exit: 1},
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
		{command: "grep", args: []string{"["}, exit: 2},
		{command: "rg", args: []string{"-n", "Special", "."}, want: "./notes.txt:2:Special note\n./sub/log:1:Special child\n"},
		{command: "rg", args: []string{"-n", "Special"}, want: "notes.txt:2:Special note\nsub/log:1:Special child\n"},
		{command: "rg", args: []string{"-n", "Special"}, stdin: "Special\n", want: "1:Special\n"},
		{command: "rg", args: []string{"Special", "-l"}, stdin: "Special\n", want: "<stdin>\n"},
		{command: "rg", args: []string{"-cl", "Special"}, stdin: "Special\n", want: "<stdin>\n"},
		{command: "rg", args: []string{"-lc", "Special"}, stdin: "Special\n", want: "1\n"},
		{command: "rg", args: []string{"-In", "Special", "."}, want: "2:Special note\n1:Special child\n"},
		{command: "wc", args: []string{"-l"}, stdin: strings.Repeat("text", 10_000) + "\nlast", want: "1\n"},
		{command: "wc", args: []string{"-l", "missing", "sub/log"}, want: "1 sub/log\n1 total\n", exit: 1},
		{command: "wc", args: []string{"-lwmc"}, stdin: "tête à\n deux", want: "1 3 12 14\n"},
		{command: "sort", args: []string{"-nru"}, stdin: "2\n10\n2\n", want: "10\n2\n"},
		{command: "sort", args: []string{"-nu"}, stdin: "9007199254740993\n1z\n01a\n2e3\n+1\n9007199254740992\n", want: "+1\n1z\n2e3\n9007199254740992\n9007199254740993\n"},
		{command: "uniq", args: []string{"-c"}, stdin: "a\na\nb\na", want: "   2 a\n   1 b\n   1 a\n"},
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

func TestTextSearchPreservesWriteError(t *testing.T) {
	call := &Call{
		Args: []string{"pattern"}, Stdin: strings.NewReader("pattern"),
		Stdout: failingTextWriter{}, Stderr: io.Discard,
	}
	if err := grepCommand(context.Background(), call); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("error = %v, want a closed pipe", err)
	}
}

type failingTextWriter struct{}

func (failingTextWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
