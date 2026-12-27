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
	stdout.Reset()
	var stderr bytes.Buffer
	call = &Call{FS: filesystem, Args: []string{"-n", "$p", "missing", "second", "missing-again"}, Stdout: &stdout, Stderr: &stderr}
	if err := sed(ctx, call); err != Exit(2) || stdout.String() != "ab\n" || !strings.Contains(stderr.String(), "missing-again") {
		t.Fatalf("sed with missing operands = %q, stderr = %q, err = %v", stdout.String(), stderr.String(), err)
	}
}

func TestEditPathOperandsAndCopyPermissions(t *testing.T) {
	ctx := context.Background()
	filesystem := navigationFixture(t)
	if err := filesystem.WriteFileMode(ctx, "/project/script", []byte("executable"), 0755); err != nil {
		t.Fatal(err)
	}
	run := func(command string, args ...string) error {
		return editCommands()[command](ctx, &Call{FS: filesystem, Args: args})
	}
	if err := run("cp", "/project/script", "/project/a.txt"); err != nil {
		t.Fatal(err)
	}
	entry, err := filesystem.Stat(ctx, "/project/a.txt")
	if err != nil || entry.Mode.Perm() != 0644 {
		t.Fatalf("overwritten mode = %v, error = %v", entry.Mode, err)
	}
	for _, test := range []struct {
		command string
		args    []string
	}{
		{"cp", []string{"/project/a.txt/", "/project/copied"}},
		{"cp", []string{"/project/a.txt", "/project/missing/../copied"}},
		{"mv", []string{"/project/a.txt/", "/project/moved"}},
		{"rm", []string{"/project/a.txt/"}},
		{"rm", []string{"/project/a.txt/missing"}},
		{"mkdir", []string{"-p", "/project/a.txt/../new"}},
		{"apply_patch", []string{"*** Begin Patch\n*** Add File: /project/a.txt/../new\n+new\n*** End Patch"}},
	} {
		if err := run(test.command, test.args...); err == nil {
			t.Errorf("%s %q succeeded", test.command, test.args)
		}
	}
	if err := run("rm", "-f", "/project/a.txt/", "/project/a.txt/missing", "/project/a.txt/../a.txt"); err != nil {
		t.Errorf("rm -f through non-directory: %v", err)
	}
	if contents, err := filesystem.ReadFile(ctx, "/project/a.txt"); err != nil || string(contents) != "executable" {
		t.Fatalf("copy contents after failed commands = %q, error = %v", contents, err)
	}
	if err := run("mkdir", "-p", "/project/first/../second"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"/project/first", "/project/second"} {
		entry, err := filesystem.Stat(ctx, name)
		if err != nil || !entry.Mode.IsDir() {
			t.Errorf("%s: entry = %v, error = %v", name, entry, err)
		}
	}
}

func TestSedReusesRegularExpressions(t *testing.T) {
	for _, test := range []struct {
		script string
		input  string
		want   string
	}{
		{`/\(a\)/s//[\1]/; //p`, "a\nb\n", "[a]\n[a]\nb\n"},
		{`/a/,//p`, "a\nb\na\nc\n", "a\na\nb\nb\na\na\nc\n"},
		{`s&x&\&&`, "x\n", "&\n"},
		{`s/x/\t\r\n/`, "x\n", "\t\r\n\n"},
	} {
		var stdout bytes.Buffer
		call := &Call{Args: []string{test.script}, Stdin: strings.NewReader(test.input), Stdout: &stdout}
		if err := sed(context.Background(), call); err != nil || stdout.String() != test.want {
			t.Errorf("sed %q output = %q, err = %v, want %q", test.script, stdout.String(), err, test.want)
		}
	}
	for _, script := range []string{`s//x/`, `s/a/\1/`, `/a/s//\1/`} {
		var stdout bytes.Buffer
		call := &Call{Args: []string{script}, Stdin: strings.NewReader("a\n"), Stdout: &stdout}
		if err := sed(context.Background(), call); err == nil || stdout.Len() != 0 {
			t.Errorf("sed %q output = %q, err = %v, want an error before output", script, stdout.String(), err)
		}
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

// rm skips "." and ".." operands, as "rm -rf .*" produces, but removes the
// other operands and exits with status 1.
func TestRemoveSkipsDotOperands(t *testing.T) {
	workspace, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	writeTestTree(t, workspace, map[string]string{"/w/.hidden": "h\n", "/w/visible": "v\n", "/w/.dir/x": "x\n"})
	stdout, stderr, status := runShellScript(t, workspace, "cd /w; rm -rf .*; echo $?; ls -a; rm ./..; echo $?")
	if status != 0 || stdout != "1\n.\n..\nvisible\n1\n" ||
		strings.Count(stderr, "refusing to remove") != 2 || !strings.HasSuffix(stderr, "rm: cannot remove './..': Is a directory\n") {
		t.Fatalf("status %d, stdout %q, stderr %q", status, stdout, stderr)
	}
}

func TestWorkingDirectoryGuardsAndRollback(t *testing.T) {
	for _, script := range []string{
		"mv ../dir /scratch",
		"result=$(cd ..; mv dir /scratch)",
		"mv ../dir ../missing ../dest",
		"result=$(cd ..; mv dir missing dest)",
		"rm -rf ../dir",
		"result=$(cd ..; rm -rf dir)",
		"mv .. ../moved",
		"mv . ../moved",
	} {
		t.Run(script, func(t *testing.T) {
			ws, _, _ := gitFixture(t)
			if err := ws.Mkdir(t.Context(), "dest", false); err != nil {
				t.Fatal(err)
			}
			stamp := ws.State.ModificationClock
			status, out, diag := runScript(t, ws, "cd dir; "+script+"; echo $?; pwd; echo \"$PWD\"; cat file.txt")
			if status != 0 || out != "1\n/project/dir\n/project/dir\nold\n" || diag == "" {
				t.Fatalf("status %d, stdout %q, stderr %q", status, out, diag)
			}
			if ws.State.Cwd != "/project/dir" || ws.State.ModificationClock != stamp {
				t.Fatalf("failed edit changed directory or tree: cwd=%q clock=%d, want %d", ws.State.Cwd, ws.State.ModificationClock, stamp)
			}
		})
	}
}

func TestDeleteCannotRemoveSuspendedWorkingDirectory(t *testing.T) {
	for _, script := range []string{
		"result=$(cd ..; find d -delete)",
		"result=$(cd ..; inner=$(find ./d -delete))",
		"true | { cd ..; find d -delete; }",
		"result=$(cd ..; rm -rf d)",
	} {
		t.Run(script, func(t *testing.T) {
			ws := syntaxWorkspace(t)
			status, out, diag := runScript(t, ws, "mkdir d; cd d; "+script+"; echo $?; pwd; test -d .")
			if status != 0 || out != "1\n/w/d\n" || !strings.Contains(diag, "directory contains the working directory") || ws.State.Cwd != "/w/d" {
				t.Fatalf("status %d, stdout %q, stderr %q, cwd %q", status, out, diag, ws.State.Cwd)
			}
		})
	}
}

func TestMoveCannotDisplaceOpenDirectory(t *testing.T) {
	for _, script := range []string{"mv ../../dir ..", "result=$(cd ../..; mv dir dest)"} {
		ws, _, _ := gitFixture(t)
		status, out, diag := runScript(t, ws, "mkdir -p dest/dir; cd dest/dir; "+script+"; echo $?; cat ../../dir/file.txt")
		if status != 0 || out != "1\nold\n" || diag == "" || ws.State.Cwd != "/project/dest/dir" {
			t.Fatalf("%q: status %d, stdout %q, stderr %q, cwd %q", script, status, out, diag, ws.State.Cwd)
		}
	}
}

func TestCopyForceRollbackAndEmptyOperands(t *testing.T) {
	ctx := t.Context()
	ws := syntaxWorkspace(t)
	if err := ws.Mkdir(ctx, "dest", false); err != nil {
		t.Fatal(err)
	}
	if err := ws.WriteFileMode(ctx, "dest/a.txt", []byte("original"), 0444); err != nil {
		t.Fatal(err)
	}
	for _, script := range []string{
		"cp -f a.txt missing dest",
		"cp a.txt ''", "cp '' a.txt", "cp -f '' dest", "cp -r dir ''",
		"mv '' a.txt", "mv a.txt ''", "mv -f '' dest",
	} {
		stamp := ws.State.ModificationClock
		status, out, diag := runScript(t, ws, script)
		if status == 0 || out != "" || diag == "" || ws.State.ModificationClock != stamp {
			t.Fatalf("%q status=%d stdout=%q stderr=%q modification clock=%d, want %d", script, status, out, diag, ws.State.ModificationClock, stamp)
		}
		entry, err := ws.Stat(ctx, "dest/a.txt")
		if err != nil || entry.Mode != 0444 {
			t.Fatalf("%q destination mode %v, err=%v", script, entry.Mode, err)
		}
		if data, err := ws.ReadFile(ctx, "dest/a.txt"); err != nil || string(data) != "original" {
			t.Fatalf("%q destination data %q, err=%v", script, data, err)
		}
	}
}

func TestCopyChecksReadPermissionBeforeForce(t *testing.T) {
	ctx := t.Context()
	ws, _, _ := gitFixture(t)
	if err := ws.WriteFileMode(ctx, "src", []byte("private"), 0244); err != nil {
		t.Fatal(err)
	}
	if err := ws.WriteFileMode(ctx, "dest", []byte("keep"), 0444); err != nil {
		t.Fatal(err)
	}
	for _, script := range []string{"cp ./src new", "cp ./src dest", "cp -f ./src dest"} {
		stamp := ws.State.ModificationClock
		status, out, diag := runScript(t, ws, script)
		if status != 1 || out != "" || diag != "cp: cannot open './src' for reading: Permission denied\n" || ws.State.ModificationClock != stamp {
			t.Fatalf("%q: status %d, stdout %q, stderr %q, clock %d, want %d", script, status, out, diag, ws.State.ModificationClock, stamp)
		}
	}
	if status, _, diag := runScript(t, ws, "mv src /scratch"); status != 1 || diag != "mv: cannot open 'src' for reading: Permission denied\n" {
		t.Fatalf("move across mounts: status %d, stderr %q", status, diag)
	}
	// A rename within one filesystem doesn't open the source for reading.
	if status, _, diag := runScript(t, ws, "mv src renamed"); status != 0 || diag != "" {
		t.Fatalf("mv: status %d, stderr %q", status, diag)
	}
	if data, err := ws.ReadFile(ctx, "renamed"); err != nil || string(data) != "private" {
		t.Fatalf("renamed: %q, %v", data, err)
	}
}
