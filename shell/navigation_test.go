package shell

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

func navigationFixture(t *testing.T) *vfs.FS {
	t.Helper()
	ctx := context.Background()
	filesystem, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := filesystem.Mkdir(ctx, "/project/pkg", true); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"/project/z.go", "/project/a.txt", "/project/.hidden", "/project/pkg/a.go"} {
		if err := filesystem.WriteFile(ctx, name, []byte(name)); err != nil {
			t.Fatal(err)
		}
	}
	return filesystem
}

func TestNavigationCommands(t *testing.T) {
	ctx := context.Background()
	filesystem := navigationFixture(t)
	commands := navigationCommands()
	for _, test := range []struct {
		command string
		args    []string
		want    string
	}{
		{command: "cd", args: []string{"/project"}},
		{command: "pwd", want: "/project\n"},
		{command: "pwd", args: []string{"-LP"}, want: "/project\n"},
		{command: "cd", args: []string{"-P", "pkg/.."}},
		{command: "cd", args: []string{""}},
		{command: "ls", want: "a.txt\npkg\nz.go\n"},
		{command: "ls", args: []string{"pkg", "z.go", "a.txt"}, want: "a.txt\nz.go\n\npkg:\na.go\n"},
		{command: "ls", args: []string{"-a"}, want: ".\n..\n.hidden\na.txt\npkg\nz.go\n"},
		{command: "ls", args: []string{"-d", "pkg"}, want: "pkg\n"},
		{command: "tree", args: []string{"-L", "1"}, want: ".\n├── a.txt\n├── pkg\n└── z.go\n\n2 directories, 2 files\n"},
		{command: "tree", want: ".\n├── a.txt\n├── pkg\n│   └── a.go\n└── z.go\n\n2 directories, 3 files\n"},
		{command: "find", args: []string{".", "-name", "*.go", "-type", "f"}, want: "./pkg/a.go\n./z.go\n"},
		{command: "find", args: []string{"./pkg/../", "-type", "f", "-name", "[!a]*.go"}, want: "./pkg/../z.go\n"},
		{command: "find", args: []string{"/project", "-type", "d", "-mindepth", "1"}, want: "/project/pkg\n"},
		{command: "find", args: []string{".", "-maxdepth", "1", "-type", "f"}, want: "./.hidden\n./a.txt\n./z.go\n"},
		{command: "find", args: []string{"a.txt", "-print", "-name", "[", "-print"}, want: "a.txt\n"},
		{command: "find", args: []string{"/", "-maxdepth", "0", "-name", "*"}, want: "/\n"},
		{command: "find", args: []string{".", "-name", "[[:alpha:]].go"}, want: "./pkg/a.go\n./z.go\n"},
		{command: "cd", args: []string{"/"}},
		{command: "pwd", want: "/\n"},
	} {
		var stdout bytes.Buffer
		call := &Call{FS: filesystem, Args: test.args, Stdout: &stdout}
		if err := commands[test.command](ctx, call); err != nil {
			t.Fatalf("%s %q: %v", test.command, test.args, err)
		}
		if got := stdout.String(); got != test.want {
			t.Errorf("%s %q: got %q, want %q", test.command, test.args, got, test.want)
		}
	}
}

func TestNavigationContinuesAfterFailedOperand(t *testing.T) {
	filesystem := navigationFixture(t)
	for _, test := range []struct {
		script string
		want   string
		status int
	}{
		{"ls -1 /project/missing /project/pkg /project/a.txt/", "/project/pkg:\na.go\n", 2},
		{"find /project/missing /project/a.txt/ /project/z.go -print", "/project/z.go\n", 1},
	} {
		var stdout, stderr bytes.Buffer
		status, err := New().Run(context.Background(), filesystem, test.script, &stdout, &stderr)
		if err != nil || status != test.status || stderr.Len() == 0 {
			t.Fatalf("%s: status = %d, error = %v, diagnostics = %q", test.script, status, err, stderr.String())
		}
		if stdout.String() != test.want {
			t.Errorf("%s: got %q, want %q", test.script, stdout.String(), test.want)
		}
	}
}

func TestFilesystemUsageDiagnostics(t *testing.T) {
	filesystem := navigationFixture(t)
	for _, tc := range []struct {
		script     string
		diagnostic string
	}{
		{"pwd -- -P", `unexpected argument "-P"`},
		{"cd / /project", "expected at most one path"},
		{"ls /project --sort=size", `unsupported option "--sort=size"`},
		{"tree -L nope", "-L requires a non-negative integer"},
		{"find . '!'", "expected a find expression"},
		{"find . '(' -name '*.go'", "expected ')'"},
		{"find . -type p", `unsupported file type "p"`},
		{"mkdir --mode=700 directory", `unsupported option "--mode=700"`},
		{"rm /project/a.txt -i", "unsupported option -i"},
		{"cp /project/a.txt", "a source and destination are required"},
		{"mv --interactive /project/a.txt /renamed", `unsupported option "--interactive"`},
		{"apply_patch --check", `unsupported option "--check"`},
		{"apply_patch --check patch", `unsupported option "--check"`},
		{"apply_patch one two", "expected at most one patch argument"},
		{"apply_patch", "a patch argument or standard input is required"},
	} {
		t.Run(tc.script, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			status, err := New().Run(context.Background(), filesystem, tc.script, &stdout, &stderr)
			command, _, _ := strings.Cut(tc.script, " ")
			if err != nil || status != 1 || stdout.Len() != 0 ||
				!strings.Contains(stderr.String(), tc.diagnostic) ||
				!strings.Contains(stderr.String(), "supported form: "+command) {
				t.Fatalf("status = %d, error = %v, stdout = %q, stderr = %q", status, err, stdout.String(), stderr.String())
			}
		})
	}
	if _, err := filesystem.Stat(context.Background(), "/project/a.txt"); err != nil {
		t.Fatalf("source after rejected commands = %v", err)
	}
	var stdout, stderr bytes.Buffer
	status, err := New().Run(context.Background(), filesystem, "ls /project/missing", &stdout, &stderr)
	if err != nil || status != 2 || stderr.Len() == 0 || strings.Contains(stderr.String(), "supported form:") {
		t.Fatalf("lookup failure: status = %d, error = %v, stderr = %q", status, err, stderr.String())
	}
}

func TestFilesystemLiteralOperandsAfterDoubleDash(t *testing.T) {
	var stdout, stderr bytes.Buffer
	filesystem := navigationFixture(t)
	script := "mkdir -- - && cd -- ./- && mkdir -- --literal && ls -d -- --literal"
	status, err := New().Run(context.Background(), filesystem, script, &stdout, &stderr)
	if err != nil || status != 0 || stdout.String() != "--literal\n" || stderr.Len() != 0 {
		t.Fatalf("status = %d, error = %v, stdout = %q, stderr = %q", status, err, stdout.String(), stderr.String())
	}
}

func TestWalkPathPrunesAndCancels(t *testing.T) {
	filesystem := navigationFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var visited []string
	err := walkPath(ctx, filesystem, "/project", func(target string, _ scm.Entry, _ int) error {
		visited = append(visited, target)
		switch target {
		case "/project/pkg":
			return fs.SkipDir
		case "/project/z.go":
			cancel()
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("walk error = %v, want context cancellation", err)
	}
	want := []string{"/project", "/project/.hidden", "/project/a.txt", "/project/pkg", "/project/z.go"}
	if len(visited) != len(want) {
		t.Fatalf("visited %q, want %q", visited, want)
	}
	for i, target := range want {
		if visited[i] != target {
			t.Fatalf("visited %q, want %q", visited, want)
		}
	}
}

func TestFindReportsSymlinkWithoutFollowingIt(t *testing.T) {
	ctx := context.Background()
	filesystem := navigationFixture(t)
	if err := filesystem.WriteFile(ctx, "/project/link", []byte("pkg")); err != nil {
		t.Fatal(err)
	}
	link := filesystem.State.Overlay["/project/link"]
	link.Mode = fs.ModeSymlink | 0o777
	filesystem.State.Overlay["/project/link"] = link

	for _, args := range [][]string{
		{"/project/link"},
		{"/project", "-type", "l"},
	} {
		var stdout bytes.Buffer
		call := &Call{FS: filesystem, Args: args, Stdout: &stdout}
		if err := navigationCommands()["find"](ctx, call); err != nil {
			t.Fatal(err)
		}
		if got, want := stdout.String(), "/project/link\n"; got != want {
			t.Fatalf("find %q output = %q, want %q", args, got, want)
		}
	}
}

func TestNavigationThroughShell(t *testing.T) {
	filesystem := navigationFixture(t)
	var stdout, stderr bytes.Buffer
	status, err := New().Run(context.Background(), filesystem, "cd /project && find . -type f -name '*.go' | sort", &stdout, &stderr)
	if err != nil || status != 0 || stderr.Len() != 0 {
		t.Fatalf("status = %d, error = %v, diagnostics = %q", status, err, stderr.String())
	}
	if got, want := stdout.String(), "./pkg/a.go\n./z.go\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
}
