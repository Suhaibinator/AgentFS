package shell

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/vfs"
)

func TestEditCommands(t *testing.T) {
	ctx := context.Background()
	filesystem, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	run := func(command string, args ...string) error {
		t.Helper()
		return editCommands()[command](ctx, &Call{FS: filesystem, Args: args})
	}
	if err := run("mkdir", "-p", "source/sub", "dest"); err != nil {
		t.Fatal(err)
	}
	if err := filesystem.WriteFileMode(ctx, "source/sub/script", []byte("original\n"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"-r", "source", "source/sub"}, {"-r", "source", "missing", "dest"},
	} {
		if err := run("cp", args...); err == nil {
			t.Fatalf("cp %q succeeded", args)
		}
	}
	for _, name := range []string{"source/sub/source", "dest/source"} {
		if _, err := filesystem.Stat(ctx, name); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%q exists after failed cp: %v", name, err)
		}
	}
	if err := run("cp", "-r", "source", "dest"); err != nil {
		t.Fatal(err)
	}
	if err := run("mv", "dest/source/sub/script", "renamed"); err != nil {
		t.Fatal(err)
	}
	entry, err := filesystem.Stat(ctx, "renamed")
	if err != nil || entry.Mode.Perm()&0111 == 0 {
		t.Fatalf("renamed mode = %v, err = %v", entry.Mode, err)
	}
	if err := run("rm", "renamed", "missing"); err == nil {
		t.Fatal("rm succeeded for missing file")
	}
	if data, err := filesystem.ReadFile(ctx, "renamed"); err != nil || string(data) != "original\n" {
		t.Fatalf("renamed after failed rm = %q, %v", data, err)
	}
	if err := run("rm", "-rf", "dest", "missing"); err != nil {
		t.Fatal(err)
	}
	if _, err := filesystem.Stat(ctx, "dest"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("dest still exists after rm: %v", err)
	}
}

func TestSed(t *testing.T) {
	ctx := context.Background()
	filesystem, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := filesystem.WriteFileMode(ctx, "script", []byte("one\nfoo foo"), 0755); err != nil {
		t.Fatal(err)
	}
	call := &Call{FS: filesystem, Args: []string{"-i", `s/\(foo\)/[\1]&/g`, "script", "missing"}}
	if err := sed(ctx, call); err == nil {
		t.Fatal("sed succeeded for missing file")
	}
	if data, err := filesystem.ReadFile(ctx, "script"); err != nil || string(data) != "one\nfoo foo" {
		t.Fatalf("script after failed sed = %q, %v", data, err)
	}
	call.Args = call.Args[:len(call.Args)-1]
	if err := sed(ctx, call); err != nil {
		t.Fatal(err)
	}
	if data, err := filesystem.ReadFile(ctx, "script"); err != nil || string(data) != "one\n[foo]foo [foo]foo" {
		t.Fatalf("script after sed = %q, %v", data, err)
	}
	entry, err := filesystem.Stat(ctx, "script")
	if err != nil || entry.Mode.Perm()&0111 == 0 {
		t.Fatalf("script mode after sed = %v, err = %v", entry.Mode, err)
	}
	var stdout bytes.Buffer
	call = &Call{Args: []string{"-n", "-e", "2,$s|cat|dog|p", "-e", "$p"}, Stdin: strings.NewReader("cat\ncat\ncat\nlast\n"), Stdout: &stdout}
	if err := sed(ctx, call); err != nil || stdout.String() != "dog\ndog\nlast\n" {
		t.Fatalf("sed stdout = %q, err = %v", stdout.String(), err)
	}
	if err := filesystem.WriteFile(ctx, "second", []byte("ab\n")); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	call = &Call{FS: filesystem, Args: []string{"-En", "2p;$s/a|ab/X/p", "script", "second"}, Stdout: &stdout}
	if err := sed(ctx, call); err != nil || stdout.String() != "[foo]foo [foo]foo\nX\n" {
		t.Fatalf("sed across file boundaries = %q, err = %v", stdout.String(), err)
	}

}

func TestShellEditingWorkflow(t *testing.T) {
	ctx := context.Background()
	filesystem, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	script := `mkdir -p dir && cd dir
apply_patch <<'PATCH'
*** Begin Patch
*** Add File: original
+one $HOME
*** End Patch
PATCH
cp original copied && sed -i 's/one/two/' copied && mv copied renamed
cat renamed && rm original
`
	code, err := New().Run(ctx, filesystem, script, &stdout, &stderr)
	if err != nil || code != 0 || stderr.Len() != 0 {
		t.Fatalf("script returned %d, %v, stderr = %q", code, err, stderr.String())
	}
	if got := stdout.String(); got != "two $HOME\n" {
		t.Fatalf("stdout = %q", got)
	}
	if _, err := filesystem.Stat(ctx, "original"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("original file after rm = %v", err)
	}
}
