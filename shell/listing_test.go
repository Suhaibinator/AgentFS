package shell

import (
	"bytes"
	"context"
	"io/fs"
	"strings"
	"testing"
)

func TestUnixModeString(t *testing.T) {
	for _, test := range []struct {
		mode fs.FileMode
		want string
	}{
		{0o644, "-rw-r--r--"},
		{fs.ModeDir | 0o755, "drwxr-xr-x"},
		{fs.ModeSymlink | 0o777, "lrwxrwxrwx"},
		{fs.ModeSetuid | fs.ModeSetgid | 0o755, "-rwsr-sr-x"},
		{fs.ModeSetuid | 0o644, "-rwSr--r--"},
		{fs.ModeDir | fs.ModeSticky | 0o777, "drwxrwxrwt"},
		{fs.ModeDir | fs.ModeSticky | 0o776, "drwxrwxrwT"},
		{fs.ModeNamedPipe | 0o600, "prw-------"},
	} {
		if got := unixMode(test.mode); got != test.want {
			t.Errorf("unixMode(%v) = %q, want %q", test.mode, got, test.want)
		}
	}
}

func TestListingLinksAndDotEntries(t *testing.T) {
	ctx := context.Background()
	filesystem := navigationFixture(t)
	for name, target := range map[string]string{"/project/link": "a.txt", "/project/dangling": "none"} {
		if err := filesystem.WriteLink(ctx, name, []byte(target), fs.ModeSymlink|0o777); err != nil {
			t.Fatal(err)
		}
	}
	if err := filesystem.WriteFile(ctx, "/project/+page", nil); err != nil {
		t.Fatal(err)
	}
	if err := filesystem.Mkdir(ctx, "/project/empty", false); err != nil {
		t.Fatal(err)
	}
	commands := navigationCommands()
	for _, test := range []struct {
		command string
		args    []string
		want    string
	}{
		{"ls", []string{"-a", "/project"}, "+page\n.\n..\n.hidden\na.txt\ndangling\nempty\nlink\npkg\nz.go\n"},
		{"ls", []string{"-l", "/project/link", "/project/dangling"}, "lrwxrwxrwx /project/dangling -> none\nlrwxrwxrwx /project/link -> a.txt\n"},
		{"ls", []string{"-l", "/project/empty"}, "total 0\n"},
		{"ls", []string{"-la", "/project/empty"}, "total 0\ndrwxr-xr-x .\ndrwxr-xr-x ..\n"},
		{"ls", []string{"-a", "/"}, ".\n..\nproject\n"},
		{"tree", []string{"/project"}, "/project\n├── +page\n├── a.txt\n├── dangling -> none\n├── empty\n├── link -> a.txt\n├── pkg\n│   └── a.go\n└── z.go\n\n3 directories, 6 files\n"},
	} {
		var stdout bytes.Buffer
		call := &Call{FS: filesystem, Args: test.args, Stdout: &stdout}
		if err := commands[test.command](ctx, call); err != nil {
			t.Fatalf("%s %q: %v", test.command, test.args, err)
		}
		if got := stdout.String(); got != test.want {
			t.Errorf("%s %s: got %q, want %q", test.command, strings.Join(test.args, " "), got, test.want)
		}
	}
}

func TestHeadTailDirectoryOperandAndSortStatus(t *testing.T) {
	ctx := context.Background()
	filesystem := navigationFixture(t)
	if err := filesystem.Chdir(ctx, "/project"); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		script, stdout string
		status         int
	}{
		{"head -n 1 pkg a.txt", "==> pkg <==\n\n==> a.txt <==\n/project/a.txt", 1},
		{"tail -n 1 a.txt pkg", "==> a.txt <==\n/project/a.txt\n==> pkg <==\n", 1},
		{"echo x | head -n 1 - pkg", "==> standard input <==\nx\n\n==> pkg <==\n", 1},
		// A count beyond the integer range means "unlimited", as in current
		// GNU coreutils. Other malformed counts are still rejected.
		{"head -n 99999999999999999999 a.txt", "/project/a.txt", 0},
		{"tail -n 99999999999999999999 a.txt", "/project/a.txt", 0},
		{"tail -n +99999999999999999999 a.txt", "", 0},
		{"head -n 99999999999999999999x a.txt", "", 1},
		{"sort a.txt missing", "", 2},
		{"sort pkg", "", 2},
		{"echo b | sort - z.go", "/project/z.go\nb\n", 0},
	} {
		var stdout, stderr bytes.Buffer
		status, err := New().Run(ctx, filesystem, test.script, &stdout, &stderr)
		if err != nil || status != test.status || stdout.String() != test.stdout || (status != 0) != (stderr.Len() > 0) {
			t.Errorf("%q: status %d err %v stdout %q stderr %q; want status %d stdout %q", test.script, status, err, stdout.String(), stderr.String(), test.status, test.stdout)
		}
	}
}
