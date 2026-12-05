package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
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
	return filepath.Join(t.TempDir(), "state.json")
}

func want(t *testing.T, got result, stdout string, code int) {
	t.Helper()
	if got.stdout != stdout || got.code != code {
		t.Fatalf("got stdout %q, exit %d (stderr %q); want %q, exit %d", got.stdout, got.code, got.stderr, stdout, code)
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
		"  continued\n"
	want(t, shellRun(t, input, "--state", state), "1\nn=3\nliteral $HOME\nmulti\nline\ncontinued\n", 0)
}

func TestStatePersistsAcrossRuns(t *testing.T) {
	state := statePath(t)
	want(t, shellRun(t, "", "--state", state, "-c", `cd /tmp && echo kept > f && export GREETING=hi && greet() { echo "$GREETING $1"; }`), "", 0)
	want(t, shellRun(t, "pwd\ncat f\ngreet you\n", "--state", state), "/tmp\nkept\nhi you\n", 0)
	if _, err := os.Stat(state); err != nil {
		t.Fatal(err)
	}
	if matches, _ := filepath.Glob(state + ".*"); len(matches) != 0 {
		t.Fatalf("temporary state files left behind: %v", matches)
	}
}

func TestReset(t *testing.T) {
	state := statePath(t)
	got := shellRun(t, "cd /tmp && echo x > f\n:reset\npwd\nls /tmp | wc -l\n", "--state", state)
	want(t, got, "/\n0\n", 0)
	if !strings.Contains(got.stderr, "fresh workspace") {
		t.Fatalf("stderr %q does not confirm the reset", got.stderr)
	}
	want(t, shellRun(t, ":help\n", "--state", state), strings.ReplaceAll(helpText, "%s", state), 0)
	want(t, shellRun(t, ":quit\necho unreachable\n", "--state", state), "", 0)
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
		{"exit inside a script", "echo a; exit 5\necho b\n", nil, "a\nb\n", 0},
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
	input := "cd /tmp\nfalse\nfor i in 1 2\ndo echo $i\ndone\n"
	code := realMain(context.Background(), []string{"--state", state}, strings.NewReader(input), &stdout, &stderr, true)
	if code != 0 || stdout.String() != "1\n2\n" {
		t.Fatalf("got exit %d, stdout %q", code, stdout.String())
	}
	if !strings.HasPrefix(stderr.String(), "AgentFS shell: no repositories mounted; state in "+state+". Type :help for help.\n") {
		t.Fatalf("missing banner: %q", stderr.String())
	}
	prompts := "agentfs:/$ agentfs:/tmp$ agentfs:/tmp [1]$ > > agentfs:/tmp$ \n"
	if !strings.HasSuffix(stderr.String(), prompts) {
		t.Fatalf("stderr %q does not end with prompts %q", stderr.String(), prompts)
	}
}

func TestInterruptDiscardsChanges(t *testing.T) {
	ws, err := newWorkspace(statePath(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	interrupts := make(chan os.Signal, 1)
	interrupts <- os.Interrupt
	var stdout, stderr bytes.Buffer
	s := &session{ws: ws, stdout: &stdout, stderr: &stderr, interactive: true, interrupts: interrupts}
	start := time.Now()
	s.execute(context.Background(), "echo x > /tmp/f; while true; do :; done")
	if s.status != 130 || !strings.Contains(stderr.String(), "interrupted") {
		t.Fatalf("status %d, stderr %q", s.status, stderr.String())
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("interrupt took %v", elapsed)
	}
	stdout.Reset()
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
	mount := []string{"--state", state, "--mount", "/repo=" + dir}
	run := func(stdin string) result { return shellRun(t, stdin, mount...) }

	want(t, run("cd /repo\nls -a\nls -l run.sh\ngit status --short | wc -l\n"),
		".\n..\nREADME.md\nrun.sh\nsrc\n-rwxr-xr-x run.sh\n0\n", 0)
	got := run("cd /repo && echo world >> README.md && git status --short && git diff\n")
	want(t, got, " M README.md\n"+
		"diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -1 +1,2 @@\n hello\n+world\n", 0)
	got = run("cd /repo && git add README.md && git commit -m 'Add world' >/dev/null && git status --short && git log --oneline | sed 's/^[0-9a-f]* //'\n")
	want(t, got, "Add world\nInitial commit\n", 0)

	// A new run imports the same files again, reproducing the commit
	// that the state file pins, so the local commit is still there.
	want(t, run("cd /repo && git log --oneline | sed 's/^[0-9a-f]* //' && cat README.md\n"), "Add world\nInitial commit\nhello\nworld\n", 0)

	got = run("cd /repo && git push && git log --oneline -n 1 | sed 's/^[0-9a-f]* //' && git status | head -n 2\n")
	if got.code != 0 || !strings.Contains(got.stdout, "Pushed ") || !strings.HasSuffix(got.stdout, "Add world\nOn branch main\nYour branch is up to date with 'origin/main'.\n") {
		t.Fatalf("push: %+v", got)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "README.md")); err != nil || string(data) != "hello\n" {
		t.Fatalf("host file changed: %q, %v", data, err)
	}

	// The pushed commit lived only in the previous run's memory.
	got = run("cd /repo\n")
	if got.code != 1 || !strings.Contains(got.stderr, "which this run's import does not contain") || !strings.Contains(got.stderr, ":reset") {
		t.Fatalf("stale mount: %+v", got)
	}
	want(t, run(":reset\ncd /repo && git log --oneline | sed 's/^[0-9a-f]* //' && cat README.md\n"), "Initial commit\nhello\n", 0)

	// Without the mount the state cannot be opened.
	got = shellRun(t, "pwd\n", "--state", state)
	if got.code != 1 || !strings.Contains(got.stderr, "no --mount /repo=DIR was given") {
		t.Fatalf("missing mount: %+v", got)
	}
}

func TestMountChangedDirectory(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"a": "1\n"})
	state := statePath(t)
	want(t, shellRun(t, "", "--state", state, "--mount", "/r="+dir, "-c", "cat /r/a"), "1\n", 0)
	writeTree(t, dir, map[string]string{"a": "2\n"})
	got := shellRun(t, "", "--state", state, "--mount", "/r="+dir, "-c", "cat /r/a")
	if got.code != 1 || !strings.Contains(got.stderr, "Run :reset") {
		t.Fatalf("changed directory: %+v", got)
	}
}

func TestMountAddedToExistingState(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"a": "1\n"})
	state := statePath(t)
	want(t, shellRun(t, "", "--state", state, "-c", "cd /tmp"), "", 0)
	want(t, shellRun(t, "", "--state", state, "--mount", "/r="+dir, "-c", "pwd; cat /r/a"), "/tmp\n1\n", 0)
}

func TestMountErrors(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"big": strings.Repeat("x", 100), "small": "y"})
	if _, _, err := readTree(dir, 50); err == nil || !strings.Contains(err.Error(), "mount a smaller directory") {
		t.Fatalf("readTree over the limit: %v", err)
	}
	files, size, err := readTree(dir, 101)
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
	got := shellRun(t, "", "--state", statePath(t), "--mount", "/a="+dir, "--mount", "/a="+dir, "-c", "true")
	if got.code != 2 || !regexp.MustCompile(`/a is mounted twice`).MatchString(got.stderr) {
		t.Errorf("duplicate mount: %+v", got)
	}
}
