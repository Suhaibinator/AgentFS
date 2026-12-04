package shell

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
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
		{command: "ls", want: "a.txt\npkg\nz.go\n"},
		{command: "ls", args: []string{"-a"}, want: ".\n..\n.hidden\na.txt\npkg\nz.go\n"},
		{command: "ls", args: []string{"-d", "pkg"}, want: "pkg\n"},
		{command: "tree", args: []string{"-L", "1"}, want: ".\n├── a.txt\n├── pkg\n└── z.go\n"},
		{command: "tree", want: ".\n├── a.txt\n├── pkg\n│   └── a.go\n└── z.go\n"},
		{command: "find", args: []string{".", "-name", "*.go", "-type", "f"}, want: "./pkg/a.go\n./z.go\n"},
		{command: "find", args: []string{"./pkg/../", "-type", "f", "-name", "[!a]*.go"}, want: "./pkg/../z.go\n"},
		{command: "find", args: []string{"/project", "-type", "d", "-mindepth", "1"}, want: "/project/pkg\n"},
		{command: "find", args: []string{".", "-maxdepth", "1", "-type", "f"}, want: "./.hidden\n./a.txt\n./z.go\n"},
		{command: "cd"},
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
