package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	agentfs "github.com/Suhaibinator/AgentFS"
	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/vfs"
)

type result struct {
	stdout, stderr string
	code           int
}

// shellRun runs the program non-interactively with the given standard input.
func shellRun(t *testing.T, stdin string, args ...string) result {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := realMain(context.Background(), args, strings.NewReader(stdin), &stdout, &stderr, false)
	return result{stdout.String(), stderr.String(), code}
}

func statePath(t *testing.T) string {
	return filepath.Join(t.TempDir(), "state.pb.zst")
}

func want(t *testing.T, got result, stdout string, code int) {
	t.Helper()
	if got.stdout != stdout || got.code != code {
		t.Fatalf("got stdout %q, exit %d (stderr %q); want %q, exit %d", got.stdout, got.code, got.stderr, stdout, code)
	}
}

func wantError(t *testing.T, got result, code int, stderr string) {
	t.Helper()
	if got.code != code || !strings.Contains(got.stderr, stderr) {
		t.Fatalf("got exit %d, stderr %q (stdout %q); want exit %d, stderr containing %q", got.code, got.stderr, got.stdout, code, stderr)
	}
}

func TestCommandFlag(t *testing.T) {
	state := statePath(t)
	script := `cd /tmp && mkdir d && echo hello > d/a.txt && echo world >> d/a.txt
ls d
cat d/a.txt | grep -n wor
for f in one two; do echo "$f"; done | grep -v x
cat <<EOF
heredoc $PWD
EOF`
	want(t, shellRun(t, "", "--state", state, "-c", script), "a.txt\n2:world\none\ntwo\nheredoc /tmp\n", 0)
}

func TestPipedScript(t *testing.T) {
	state := statePath(t)
	input := "cd /scratch\n" +
		"printf 'b\\na\\nb\\n' > f\n" +
		"sort f |\n" +
		"  uniq -c |\n" +
		"  grep -c b\n" +
		"for i in 1 2 3\n" +
		"do\n" +
		"  echo \"n=$i\"\n" +
		"done | tail -n 1\n" +
		"cat <<'EOF'\n" +
		"literal $HOME\n" +
		"EOF\n" +
		"echo 'multi\n" +
		"line' && echo \\\n" +
		"  continued\n" +
		"false\n" +
		"echo $?\n" +
		"echo $?\n"
	want(t, shellRun(t, input, "--state", state), "1\nn=3\nliteral $HOME\nmulti\nline\ncontinued\n1\n0\n", 0)
}

func TestStatePersistsAcrossRuns(t *testing.T) {
	state := statePath(t)
	want(t, shellRun(t, "", "--state", state, "-c", `cd /tmp && echo kept > f && export GREETING=hi && greet() { echo "$GREETING $1"; }`), "", 0)
	want(t, shellRun(t, "pwd\ncat f\ngreet you\n", "--state", state), "/tmp\nkept\nhi you\n", 0)
	if matches, _ := filepath.Glob(state + "*.tmp"); len(matches) != 0 {
		t.Fatalf("temporary files left behind: %v", matches)
	}
	if err := os.Chmod(state, 0o644); err != nil {
		t.Fatal(err)
	}
	want(t, shellRun(t, "", "--state", state, "-c", "echo again > f"), "", 0)
	if info, err := os.Stat(state); err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("state file mode changed: %v, %v", info.Mode(), err)
	}
}

func TestReset(t *testing.T) {
	state := statePath(t)
	got := shellRun(t, "cd /tmp && echo x > f\n:reset\npwd\nls /tmp | wc -l\n", "--state", state)
	want(t, got, "/\n0\n", 0)
	if !strings.Contains(got.stderr, "fresh workspace") {
		t.Fatalf("stderr %q does not confirm the reset", got.stderr)
	}
	want(t, shellRun(t, ":help\n", "--state", state), strings.ReplaceAll(helpText, "%[1]s", state), 0)
	want(t, shellRun(t, ":quit\necho unreachable\n", "--state", state), "", 0)
}

// TestStateFileFormat checks that the state file is the service's snapshot,
// which vfs.DecodeState reads, and that a damaged one is refused and kept.
func TestStateFileFormat(t *testing.T) {
	state := statePath(t)
	want(t, shellRun(t, "", "--state", state, "-c", "cd /scratch && echo hi > f && GREETING=hello"), "", 0)
	data, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := vfs.DecodeState(data, agentfs.DefaultMaxStateBytes)
	if err != nil {
		t.Fatalf("DecodeState: %v", err)
	}
	if decoded.Cwd != "/scratch" || decoded.Env["GREETING"] != "hello" || decoded.Overlay["/scratch/f"].Kind != vfs.File {
		t.Fatalf("decoded state: cwd %q, env %v, overlay %v", decoded.Cwd, decoded.Env, decoded.Overlay)
	}
	if !bytes.HasPrefix(data, []byte{0x28, 0xb5, 0x2f, 0xfd}) {
		t.Fatalf("state file is not a Zstandard frame: % x", data[:min(len(data), 8)])
	}
	want(t, shellRun(t, "", "--state", state, "-c", "pwd; cat f; echo $GREETING"), "/scratch\nhi\nhello\n", 0)

	// A truncated snapshot, or a state file from before snapshots, is not
	// a state file: it is neither run nor replaced.
	for _, damaged := range [][]byte{data[:len(data)-1], []byte(`{"cwd":"/","overlay":{}}`)} {
		if err := os.WriteFile(state, damaged, 0o600); err != nil {
			t.Fatal(err)
		}
		wantError(t, shellRun(t, ":reset\n", "--state", state), 1, state+" is not an AgentFS state file")
		if after, _ := os.ReadFile(state); !bytes.Equal(after, damaged) {
			t.Fatalf("damaged state file replaced: %q", after)
		}
	}
}

// TestStateTooLarge checks that a state over the service's limit is not
// saved, and the previous state file stays.
func TestStateTooLarge(t *testing.T) {
	state := statePath(t)
	want(t, shellRun(t, "", "--state", state, "-c", "true"), "", 0)
	before, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := openWorkspace(context.Background(), state, nil, defaultMaxImportBytes, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	big := freshState()
	big.Env["BIG"] = strings.Repeat("x", agentfs.DefaultMaxStateBytes)
	if err := ws.save(big); !errors.Is(err, vfs.ErrStateTooLarge) || !strings.Contains(err.Error(), "(33554432 bytes)") {
		t.Fatalf("save over the limit: %v", err)
	}
	if after, _ := os.ReadFile(state); !bytes.Equal(after, before) {
		t.Fatal("an oversized state replaced the state file")
	}
}

func TestStateFileChecks(t *testing.T) {
	dir := t.TempDir()
	other := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(other, []byte("my notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantError(t, shellRun(t, "", "--state", other, "-c", "true"), 1, other+" is not an AgentFS state file")
	if data, _ := os.ReadFile(other); string(data) != "my notes\n" {
		t.Fatalf("notes changed: %q", data)
	}

	// :reset refuses to replace a file that stopped being a state file.
	state := filepath.Join(dir, "state.pb.zst")
	want(t, shellRun(t, "", "--state", state, "-c", "true"), "", 0)
	ws, err := openWorkspace(context.Background(), state, nil, defaultMaxImportBytes, false, os.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state, []byte("not a state file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ws.reset(context.Background(), io.Discard); err == nil || !strings.Contains(err.Error(), state+" is not an AgentFS state file") {
		t.Fatalf("reset over a foreign file: %v", err)
	}
	if _, _, err := ws.run(context.Background(), "true", 0, os.Stdout, os.Stderr); err == nil || ws.cwd != "?" {
		t.Fatalf("run over a foreign file: %v, prompt directory %q", err, ws.cwd)
	}
	if data, _ := os.ReadFile(state); string(data) != "not a state file" {
		t.Fatalf("foreign file replaced: %q", data)
	}

	// An empty file is a new session.
	empty := filepath.Join(dir, "empty.pb.zst")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	want(t, shellRun(t, "", "--state", empty, "-c", "pwd"), "/\n", 0)

	readOnly := filepath.Join(dir, "ro.pb.zst")
	want(t, shellRun(t, "", "--state", readOnly, "-c", "true"), "", 0)
	if err := os.Chmod(readOnly, 0o444); err != nil {
		t.Fatal(err)
	}
	wantError(t, shellRun(t, "", "--state", readOnly, "-c", "true"), 1, readOnly+" is read-only")

	missing := filepath.Join(dir, "missing", "state.pb.zst")
	got := shellRun(t, "", "--state", missing, "-c", "true")
	wantError(t, got, 1, "cannot write the state file "+missing+": ")
	if strings.Contains(got.stderr, ".tmp") {
		t.Fatalf("error names a temporary file: %q", got.stderr)
	}

	// The -c mode cannot use :reset, so its advice differs.
	if err := os.Remove(state); err != nil {
		t.Fatal(err)
	}
	want(t, shellRun(t, "", "--state", state, "-c", "true"), "", 0)
	ws, err = openWorkspace(context.Background(), state, nil, defaultMaxImportBytes, false, os.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(state)
	if _, _, err := ws.run(context.Background(), "true", 0, os.Stdout, os.Stderr); err == nil || !strings.Contains(err.Error(), ":reset") {
		t.Fatalf("missing state in a session: %v", err)
	}
	want(t, shellRun(t, "", "--state", state, "-c", "true"), "", 0)
}

func TestExitCodes(t *testing.T) {
	state := statePath(t)
	for _, c := range []struct {
		name, stdin string
		args        []string
		stdout      string
		code        int
	}{
		{"-c false", "", []string{"-c", "false"}, "", 1},
		{"-c exit", "", []string{"-c", "exit 3; echo no"}, "", 3},
		{"-c syntax error", "", []string{"-c", "echo ("}, "", 2},
		{"-c unknown command", "", []string{"-c", "nosuchcommand"}, "", 127},
		{"last command", "false\ntrue\n", nil, "", 0},
		{"last command fails", "true\nfalse\n", nil, "", 1},
		{"exit stops input", "echo a\nexit 4\necho b\n", nil, "a\n", 4},
		{"bare exit keeps status", "false\nexit\n", nil, "", 1},
		{"exit in a list", "echo a; exit 5\necho b\n", nil, "a\n", 5},
		{"exit in a compound command", "if true; then\nexit 6\nfi\necho b\n", nil, "", 6},
		{"exit after a failure", "cd /missing || exit 7\necho b\n", nil, "", 7},
		{"exit in a pipeline stage", "echo | exit 8\necho b\n", nil, "b\n", 0},
		{"set -e ends only its line", "set -e; false; echo no\necho b\n", nil, "b\n", 0},
		{"unterminated input", "echo 'open\n", nil, "", 2},
		{"bad flag", "", []string{"--nope"}, "", 2},
		{"extra argument", "", []string{"script.sh"}, "", 2},
		{"bad mount", "", []string{"--mount", "repo"}, "", 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			want(t, shellRun(t, c.stdin, append([]string{"--state", state}, c.args...)...), c.stdout, c.code)
		})
	}
}

func TestIncomplete(t *testing.T) {
	for _, c := range []struct {
		src  string
		open bool
	}{
		{"echo hi\n", false},
		{"echo 'hi\n", true},
		{"echo \"hi\n", true},
		{"echo 'a\nb'\n", false},
		{"echo a |\n", true},
		{"true &&\n", true},
		{"false ||\n", true},
		{"echo a \\\n", true},
		{"echo a \\\\\n", false},
		{"for i in 1 2\n", true},
		{"for i in 1 2; do\n", true},
		{"for i in 1 2; do echo $i\n", true},
		{"for i in 1 2; do echo $i; done\n", false},
		{"while true; do\n", true},
		{"if true; then\n", true},
		{"if true; then echo; fi\n", false},
		{"case x in\n", true},
		{"f() {\n", true},
		{"f() { echo; }\n", false},
		{"{ echo\n", true},
		{"echo $(\n", true},
		{"cat <<EOF\n", true},
		{"cat <<EOF\nbody\n", true},
		{"cat <<EOF\nbody\nEOF\n", false},
		{"cat <<-EOF\n\tbody\n\tEOF\n", false},
		{"echo )\n", false}, // a syntax error, not an incomplete input
		{"\n", false},
	} {
		if got := incomplete(c.src); got != c.open {
			t.Errorf("incomplete(%q) = %v, want %v", c.src, got, c.open)
		}
	}
}

func TestInteractivePrompt(t *testing.T) {
	state := statePath(t)
	var stdout, stderr bytes.Buffer
	input := "cd /tmp\nfalse\nfor i in 1 2\ndo echo $i\ndone\nfor i in 1\n"
	code := realMain(context.Background(), []string{"--state", state}, strings.NewReader(input), &stdout, &stderr, true)
	if code != 0 || stdout.String() != "1\n2\n" {
		t.Fatalf("got exit %d, stdout %q", code, stdout.String())
	}
	if !strings.HasPrefix(stderr.String(), "AgentFS shell: no repositories mounted; state in "+state+". Type :help for help.\n") {
		t.Fatalf("missing banner: %q", stderr.String())
	}
	// End of input at the continuation prompt drops the unfinished loop
	// and returns to the prompt.
	prompts := "agentfs:/$ agentfs:/tmp$ agentfs:/tmp [1]$ > > agentfs:/tmp$ > \nagentfs:/tmp$ \n"
	if !strings.HasSuffix(stderr.String(), prompts) {
		t.Fatalf("stderr %q does not end with prompts %q", stderr.String(), prompts)
	}
}

func TestInterruptDiscardsChangesAndTypeahead(t *testing.T) {
	ws, err := openWorkspace(context.Background(), statePath(t), nil, defaultMaxImportBytes, false, os.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	interrupts := make(chan os.Signal, 1)
	// A command that is interrupted while it runs, as by Ctrl-C.
	ws.engine.Commands["interrupt-me"] = func(ctx context.Context, _ *shell.Call) error {
		interrupts <- os.Interrupt
		<-ctx.Done()
		return ctx.Err()
	}
	var stdout, stderr bytes.Buffer
	s := &session{ws: ws, stdout: &stdout, stderr: &stderr, interactive: true, interrupts: interrupts, prompts: &stderr}
	code := s.loop(context.Background(), strings.NewReader("echo x > /tmp/f; interrupt-me\necho typed-ahead\n"))
	if code != 130 || stdout.String() != "" || !strings.Contains(stderr.String(), "interrupted") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
	s.execute(context.Background(), "ls /tmp")
	if s.status != 0 || stdout.String() != "" {
		t.Fatalf("interrupted command changed the workspace: status %d, ls %q", s.status, stdout.String())
	}
}

// writeTree creates files under dir. A name ending in * is executable.
func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, data := range files {
		mode := os.FileMode(0o644)
		if trimmed, ok := strings.CutSuffix(name, "*"); ok {
			name, mode = trimmed, 0o755
		}
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
	}
}

const subjects = "git log --oneline | sed 's/^[0-9a-f]* //'"

func TestMountGitWorkflow(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"README.md": "hello\n", "src/main.go": "package main\n", "run.sh*": "#!/bin/sh\n",
		".git/HEAD": "ref: refs/heads/main\n", "sub/.git": "gitdir: elsewhere\n",
	})
	if err := os.Symlink("README.md", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	state := statePath(t)
	run := func(stdin string) result { return shellRun(t, stdin, "--state", state) }

	want(t, shellRun(t, "cd /repo\nls -a\nls -l run.sh link\ngit status --short | wc -l\n", "--state", state, "--mount", "/repo="+dir),
		".\n..\nREADME.md\nlink\nrun.sh\nsrc\nlrwxrwxrwx link -> README.md\n-rwxr-xr-x run.sh\n0\n", 0)
	got := run("cd /repo && echo world >> README.md && git status --short && git diff\n")
	want(t, got, " M README.md\n"+
		"diff --git a/README.md b/README.md\nindex ce01362..94954ab 100644\n--- a/README.md\n+++ b/README.md\n@@ -1 +1,2 @@\n hello\n+world\n", 0)
	got = run("cd /repo && git add README.md && git commit -m 'Add world' >/dev/null && git status --short && " + subjects + "\n")
	want(t, got, "Add world\nInitial commit\n", 0)

	got = run("cd /repo && git push && git status | head -n 2\n")
	if got.code != 0 || !strings.Contains(got.stdout, "Pushed ") || !strings.HasSuffix(got.stdout, "On branch main\nYour branch is up to date with 'origin/main'.\n") {
		t.Fatalf("push: %+v", got)
	}

	// The session no longer needs the host directory: the push persists
	// in the remote file, and edits there do not reach the session.
	writeTree(t, dir, map[string]string{"README.md": "changed on the host\n"})
	want(t, run("cd /repo && "+subjects+" && git status --short && cat README.md\n"), "Add world\nInitial commit\nhello\nworld\n", 0)
	got = shellRun(t, "cat /repo/README.md\n", "--state", state, "--mount", "/repo="+dir)
	want(t, got, "hello\nworld\n", 0)
	if got.stderr != "" {
		t.Fatalf("note for the same directory: %q", got.stderr)
	}
	other := t.TempDir()
	got = shellRun(t, "cat /repo/README.md\n", "--state", state, "--mount", "/repo="+other)
	want(t, got, "hello\nworld\n", 0)
	if !strings.Contains(got.stderr, "ignoring --mount /repo="+other+": the session mounts /repo from "+dir) {
		t.Fatalf("no warning about the ignored mount: %q", got.stderr)
	}

	// :reset imports the recorded directory again and names it.
	got = run(":reset\ncd /repo && " + subjects + " && cat README.md\n")
	want(t, got, "Initial commit\nchanged on the host\n", 0)
	if !strings.Contains(got.stderr, "importing /repo from "+dir+"\n") {
		t.Fatalf("reset did not name the directory: %q", got.stderr)
	}

	if data, err := os.ReadFile(filepath.Join(dir, "README.md")); err != nil || string(data) != "changed on the host\n" {
		t.Fatalf("host file changed: %q, %v", data, err)
	}
}

func TestStateFileInsideMount(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"a": "1\n"})
	state := filepath.Join(dir, defaultStatePath)
	if err := os.WriteFile(state+".123.tmp", []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state+historySuffix, []byte(`"ls"`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		want(t, shellRun(t, "", "--state", state, "--mount", "/repo="+dir, "-c", "cd /repo && ls && git status --short"), "a\n", 0)
	}
	want(t, shellRun(t, ":reset\nls /repo\n", "--state", state), "a\n", 0)
}

func TestMountAddedToExistingSession(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"a": "1\n"})
	state := statePath(t)
	want(t, shellRun(t, "", "--state", state, "-c", "cd /tmp"), "", 0)
	want(t, shellRun(t, "", "--state", state, "--mount", "/r="+dir, "-c", "pwd; cat /r/a"), "/tmp\n1\n", 0)
	want(t, shellRun(t, "", "--state", state, "-c", "cat /r/a"), "1\n", 0)
}

func TestMountErrors(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"big": strings.Repeat("x", 100), "small": "y"})
	never := func(string) bool { return false }
	if _, _, err := readTree(dir, 50, never); !errors.Is(err, errTooLarge) {
		t.Fatalf("readTree over the limit: %v", err)
	}
	files, size, err := readTree(dir, 101, never)
	if err != nil || len(files) != 2 || size != 101 {
		t.Fatalf("readTree: %d files, %d bytes, %v", len(files), size, err)
	}
	for _, c := range []struct{ flag, stderr string }{
		{"repo=" + dir, "clean absolute path"},
		{"/=" + dir, "clean absolute path"},
		{"/r/=" + dir, "clean absolute path"},
		{"/r", "want PATH=DIR"},
		{"/r=" + filepath.Join(dir, "missing"), "no such file"},
		{"/r=" + filepath.Join(dir, "small"), "not a directory"},
	} {
		got := shellRun(t, "", "--state", statePath(t), "--mount", c.flag, "-c", "true")
		if got.code == 0 || !strings.Contains(got.stderr, c.stderr) {
			t.Errorf("--mount %s: %+v, want stderr containing %q", c.flag, got, c.stderr)
		}
	}
	wantError(t, shellRun(t, "", "--state", statePath(t), "--mount", "/a="+dir, "--mount", "/a="+dir, "-c", "true"), 2, "/a is mounted twice")

	// Overlapping mounts fail before anything runs or is saved.
	state := statePath(t)
	wantError(t, shellRun(t, "", "--state", state, "--mount", "/a="+dir, "--mount", "/a/b="+dir, "-c", "echo ran"), 1, "overlaps")
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Fatalf("state file created: %v", err)
	}
}

func TestIsTerminal(t *testing.T) {
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if isTerminal(null) {
		t.Fatal("isTerminal(/dev/null) = true")
	}
}

func TestFailedResetKeepsSession(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "src")
	writeTree(t, dir, map[string]string{"a": "1\n"})
	state := statePath(t)
	want(t, shellRun(t, "", "--state", state, "--mount", "/repo="+dir, "-c", "echo 2 > /repo/a"), "", 0)
	before, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	got := shellRun(t, ":reset\n", "--state", state)
	wantError(t, got, 1, "mount /repo: ")
	if after, _ := os.ReadFile(state); !bytes.Equal(after, before) {
		t.Fatal("a failed reset changed the state file")
	}
	want(t, shellRun(t, ":reset\ncat /repo/a\n", "--state", state), "2\n", 0)
}

func TestPromptsOnTerminalStdout(t *testing.T) {
	var stderr bytes.Buffer
	if got := promptWriter(&bytes.Buffer{}, &stderr); got != &stderr {
		t.Fatal("prompts for a buffer go to stdout")
	}
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	if got := promptWriter(null, &stderr); got != &stderr {
		t.Fatal("prompts for /dev/null go to stdout")
	}

	// With prompts on stdout, as for a terminal, the banner and
	// diagnostics stay on stderr.
	ws, err := openWorkspace(context.Background(), statePath(t), nil, defaultMaxImportBytes, false, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	s := &session{ws: ws, stdout: &stdout, stderr: &stderr, interactive: true, prompts: &stdout}
	s.loop(context.Background(), strings.NewReader("echo hi\nfor i in 1\ndo nosuch; done\n"))
	if want := "agentfs:/$ hi\nagentfs:/$ > agentfs:/ [127]$ "; stdout.String() != want {
		t.Fatalf("stdout %q, want %q", stdout.String(), want)
	}
	if !strings.Contains(stderr.String(), "nosuch: command not found") || strings.Contains(stderr.String(), "agentfs:/") {
		t.Fatalf("stderr %q", stderr.String())
	}
}

func TestUnreadableFiles(t *testing.T) {
	dir := t.TempDir()
	wantError(t, shellRun(t, "", "--state", dir, "-c", "true"), 1, dir+" is not a regular file")
	if os.Geteuid() == 0 {
		t.Skip("root can read files without read permission")
	}
	state := filepath.Join(dir, "state.pb.zst")
	want(t, shellRun(t, "", "--state", state, "--mount", "/repo="+t.TempDir(), "-c", "cd /tmp"), "", 0)
	for _, name := range []string{state, state + remoteSuffix} {
		before, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(name, 0o200); err != nil {
			t.Fatal(err)
		}
		wantError(t, shellRun(t, "", "--state", state, "-c", "true"), 1, name+": permission denied")
		if err := os.Chmod(name, 0o600); err != nil {
			t.Fatal(err)
		}
		if after, _ := os.ReadFile(name); !bytes.Equal(after, before) {
			t.Fatalf("%s was replaced", name)
		}
	}
	want(t, shellRun(t, "", "--state", state, "-c", "pwd"), "/tmp\n", 0)
}

func TestSessionsShareRemote(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"a": "1\n"})
	state := statePath(t)
	want(t, shellRun(t, "", "--state", state, "--mount", "/repo="+dir, "-c", "true"), "", 0)
	before, err := os.ReadFile(state + remoteSuffix)
	if err != nil {
		t.Fatal(err)
	}
	a, err := openWorkspace(context.Background(), state, nil, defaultMaxImportBytes, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	b, err := openWorkspace(context.Background(), state, nil, defaultMaxImportBytes, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	run := func(w *workspace, script string) (string, string, error) {
		var stdout, stderr bytes.Buffer
		_, _, err := w.run(context.Background(), script, 0, &stdout, &stderr)
		return stdout.String(), stderr.String(), err
	}
	if out, errOut, err := run(a, "cd /repo && echo 2 > a && git add a && git commit -m two >/dev/null && git push >/dev/null"); err != nil || errOut != "" {
		t.Fatalf("push in A: %q, %q, %v", out, errOut, err)
	}
	if out, errOut, err := run(b, "cat /repo/a && cd /repo && git log --oneline | wc -l"); err != nil || out != "2\n2\n" {
		t.Fatalf("B after A pushed: %q, %q, %v", out, errOut, err)
	}

	// An older remote file lacks the pushed commit.
	if err := os.WriteFile(state+remoteSuffix, before, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := run(b, "ls /repo"); err == nil || !strings.Contains(err.Error(), "doesn't contain commit") || !strings.Contains(err.Error(), "for /repo; another session may have changed it") {
		t.Fatalf("B with an older remote file: %v", err)
	}
	wantError(t, shellRun(t, "", "--state", state, "-c", "true"), 1, "doesn't contain commit")
}

func TestNewStateKeepsRepositories(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"a": "1\n"})
	state := statePath(t)
	want(t, shellRun(t, "", "--state", state, "--mount", "/repo="+dir, "-c", "cd /repo && echo 2 > a && git add a && git commit -m two >/dev/null && git push >/dev/null"), "", 0)
	if err := os.Remove(state); err != nil {
		t.Fatal(err)
	}
	want(t, shellRun(t, "", "--state", state, "-c", "pwd && cat /repo/a && cd /repo && git status --short && "+subjects), "/\n2\ntwo\nInitial commit\n", 0)
	got := shellRun(t, ":reset\ncat /repo/a\n", "--state", state)
	want(t, got, "1\n", 0)
	if !strings.Contains(got.stderr, "importing /repo from "+dir) {
		t.Fatalf("sources were lost: %q", got.stderr)
	}
}

func TestResetUsesOnlyThisRunsMounts(t *testing.T) {
	a, c := t.TempDir(), t.TempDir()
	writeTree(t, a, map[string]string{"x": "a\n"})
	writeTree(t, c, map[string]string{"x": "c\n"})
	state := statePath(t)
	want(t, shellRun(t, "", "--state", state, "--mount", "/a="+a, "-c", "true"), "", 0)
	got := shellRun(t, ":reset\nls /\n", "--state", state, "--mount", "/c="+c)
	want(t, got, "c\nscratch\ntmp\n", 0)
	if !strings.Contains(got.stderr, "importing /c from "+c+"\n") || strings.Contains(got.stderr, "importing /a") {
		t.Fatalf("reset imports: %q", got.stderr)
	}
}

func TestMaxImport(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"big": strings.Repeat("x", 3<<19)})
	wantError(t, shellRun(t, "", "--state", statePath(t), "--max-import", "1", "--mount", "/r="+dir, "-c", "true"), 1, "more than the 1 MiB limit; mount a smaller directory or raise --max-import")
	want(t, shellRun(t, "", "--state", statePath(t), "--max-import", "2", "--mount", "/r="+dir, "-c", "wc -c < /r/big"), "1572864\n", 0)
	wantError(t, shellRun(t, "", "--state", statePath(t), "--max-import", "0", "-c", "true"), 2, "--max-import")
	// The limit covers all imports together, and the message names the
	// whole limit rather than what was left of it.
	wantError(t, shellRun(t, "", "--state", statePath(t), "--max-import", "2", "--mount", "/a="+dir, "--mount", "/b="+dir, "-c", "true"), 1,
		"mount /b: the imported directories hold more than the 2 MiB limit")
}

// fakeEditor returns scripted lines; "^C" stands for Ctrl-C.
type fakeEditor struct {
	lines, prompts, history []string
	discarded               int
}

func (f *fakeEditor) readLine(prompt string) (string, error) {
	f.prompts = append(f.prompts, prompt)
	if len(f.lines) == 0 {
		return "", io.EOF
	}
	line := f.lines[0]
	f.lines = f.lines[1:]
	if line == "^C" {
		return "", errInterrupted
	}
	return line, nil
}

func (f *fakeEditor) addHistory(command string) error {
	f.history = append(f.history, command)
	return nil
}

func (f *fakeEditor) discardInput() { f.discarded++ }

func TestLineEditorSession(t *testing.T) {
	ws, err := openWorkspace(context.Background(), statePath(t), nil, defaultMaxImportBytes, false, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	interrupts := make(chan os.Signal, 1)
	ws.engine.Commands["interrupt-me"] = func(ctx context.Context, _ *shell.Call) error {
		interrupts <- os.Interrupt
		<-ctx.Done()
		return ctx.Err()
	}
	ed := &fakeEditor{lines: []string{
		"cd /tmp", "", ":help", "for i in 1 2", "do echo $i", "done",
		"echo 'open", "^C", "for i in 1 2\ndo echo r$i\ndone", "interrupt-me", "false",
	}}
	var stdout, stderr bytes.Buffer
	s := &session{ws: ws, stdout: &stdout, stderr: &stderr, interactive: true, interrupts: interrupts, prompts: &stdout, editor: ed}
	code := s.loop(context.Background(), strings.NewReader("ignored\n"))
	if code != 1 || !strings.HasSuffix(stdout.String(), "1\n2\nr1\nr2\n") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
	wantHistory := []string{"cd /tmp", "for i in 1 2\ndo echo $i\ndone", "for i in 1 2\ndo echo r$i\ndone", "interrupt-me", "false"}
	if !slices.Equal(ed.history, wantHistory) {
		t.Fatalf("history %q, want %q", ed.history, wantHistory)
	}
	wantPrompts := []string{"agentfs:/$ ", "agentfs:/tmp$ ", "agentfs:/tmp$ ", "agentfs:/tmp$ ", "> ", "> ",
		"agentfs:/tmp$ ", "> ", "agentfs:/tmp$ ", "agentfs:/tmp$ ", "agentfs:/tmp [130]$ ", "agentfs:/tmp [1]$ "}
	if !slices.Equal(ed.prompts, wantPrompts) {
		t.Fatalf("prompts %q, want %q", ed.prompts, wantPrompts)
	}
	if ed.discarded != 1 || !strings.Contains(stderr.String(), "interrupted") {
		t.Fatalf("discarded %d times, stderr %q", ed.discarded, stderr.String())
	}
}
