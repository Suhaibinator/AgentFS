package main

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/internal/fakegithub"
	"github.com/Suhaibinator/AgentFS/internal/searchscope"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/github"
	"github.com/Suhaibinator/AgentFS/scm/snapshot"
	"github.com/klauspost/compress/zstd"
)

// fakeGitHub serves octo/hello, whose default branch is trunk. Git content
// lives in memory, since the GitHub fake serves no Git objects, and the
// forge is the GitHub provider talking to the fake.
type fakeGitHub struct {
	server *fakegithub.Server
	memory *scm.Memory
	tokens []string // the tokens the program connected with
}

type fakeProvider struct {
	*scm.Memory
	forge *github.Provider
}

func (p fakeProvider) Forge() (scm.Forge, bool) { return p.forge, true }

const helloRepo = "octo/hello"

// useFakeGitHub points the program at a new fake GitHub, with the fake's
// token in GITHUB_TOKEN and no gh on PATH.
func useFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	f := &fakeGitHub{server: fakegithub.New(t), memory: scm.NewMemory()}
	trunk, err := f.memory.Seed(helloRepo, "trunk", map[string][]byte{
		"README.md": []byte("# hello\n"), "cmd/hello/main.go": []byte("package main\n\nfunc main() {}\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.memory.CreateTag(helloRepo, "v1.0", trunk); err != nil {
		t.Fatal(err)
	}
	if err := f.memory.CreateBranch(helloRepo, "fix", trunk); err != nil {
		t.Fatal(err)
	}
	f.server.Lock()
	repo := f.server.AddRepo("octo", "hello")
	repo.DefaultBranch, repo.Branches = "trunk", map[string]string{"trunk": trunk, "fix": trunk}
	f.server.AddPull(repo, "fix", "Fix greeting", "Fixes it.")
	f.server.Unlock()

	previous := connectGitHub
	t.Cleanup(func() { connectGitHub = previous })
	connectGitHub = func(token string) (*gitHubConn, error) {
		f.tokens = append(f.tokens, token)
		forge, err := github.New(f.server.APIURL, token, f.server.Client())
		if err != nil {
			return nil, err
		}
		return &gitHubConn{provider: fakeProvider{Memory: f.memory, forge: forge}}, nil
	}
	t.Setenv("GITHUB_TOKEN", fakegithub.Token)
	t.Setenv("GH_TOKEN", "")
	t.Setenv("PATH", t.TempDir())
	return f
}

func (f *fakeGitHub) tip(t *testing.T, branch string) string {
	t.Helper()
	id, err := f.memory.Resolve(context.Background(), helloRepo, "refs/heads/"+branch)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// writes returns the requests that changed the fake.
func (f *fakeGitHub) writes() []fakegithub.Request {
	var writes []fakegithub.Request
	for _, r := range f.server.Requests() {
		if r.IsWrite() {
			writes = append(writes, r)
		}
	}
	return writes
}

func TestGitHubMount(t *testing.T) {
	useFakeGitHub(t)
	state := statePath(t)
	got := shellRun(t, "", "--state", state, "--github", "/hello="+helloRepo, "-c",
		"ls /hello && cat /hello/README.md && grep -rn 'func main' /hello && cd /hello && git status | head -n 1 && gh pr list | grep -o '1.Fix greeting.fix.OPEN'")
	want(t, got, "README.md\ncmd\n# hello\n/hello/cmd/hello/main.go:3:func main() {}\nOn branch trunk\n1\tFix greeting\tfix\tOPEN\n", 0)
	if got.stderr != "" {
		t.Fatalf("stderr %q", got.stderr)
	}

	// The banner names the repository, its branch and its access.
	var stdout, stderr bytes.Buffer
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"a": "1\n"})
	realMain(context.Background(), []string{"--state", state, "--mount", "/local=" + dir}, strings.NewReader(""), &stdout, &stderr, true)
	if want := "AgentFS shell: mounted /hello -> github.com/octo/hello@trunk (read-only), /local (from " + dir + "); state in "; !strings.HasPrefix(stderr.String(), want) {
		t.Fatalf("banner %q, want prefix %q", stderr.String(), want)
	}
}

type gitHubSearchRecorder struct {
	scm.Provider
	searches [][4]string
	ordinary int
	denied   string
}

func (p *gitHubSearchRecorder) ReadFile(ctx context.Context, repo, commit, name string) ([]byte, error) {
	p.ordinary++
	return p.Provider.ReadFile(ctx, repo, commit, name)
}

func (p *gitHubSearchRecorder) ReadFileForSearch(ctx context.Context, repo, commit, name string, literal searchscope.Literal) ([]byte, error) {
	p.searches = append(p.searches, [4]string{repo, commit, name, string(literal)})
	if name == p.denied {
		return nil, fs.ErrPermission
	}
	data, err := p.Provider.ReadFile(ctx, repo, commit, name)
	if err == nil && literal.Excludes(data) {
		return nil, nil
	}
	return data, err
}

func TestGitHubSearchFileReads(t *testing.T) {
	f := useFakeGitHub(t)
	var diag bytes.Buffer
	ws, err := openWorkspace(t.Context(), statePath(t), []mountSpec{{"/hello", gitHubPrefix + helloRepo}}, defaultMaxImportBytes, false, &diag)
	if err != nil {
		t.Fatal(err)
	}
	reader := &gitHubSearchRecorder{Provider: ws.github.Provider}
	ws.github.Provider = reader
	run := func(code int, stdout, stderr string) {
		t.Helper()
		var out bytes.Buffer
		status, exited, err := ws.run(t.Context(), "rg -lF 'func main' /hello", 0, &out, &diag)
		if err != nil || exited || status != code || out.String() != stdout || diag.String() != stderr {
			t.Fatalf("rg: status %d, exited %v, error %v, stdout %q, stderr %q", status, exited, err, &out, &diag)
		}
		diag.Reset()
	}
	run(0, "/hello/cmd/hello/main.go\n", "")
	pin := f.tip(t, "trunk")
	wantReads := [][4]string{
		{helloRepo, pin, "README.md", "func main"},
		{helloRepo, pin, "cmd/hello/main.go", "func main"},
	}
	if !slices.Equal(reader.searches, wantReads) || reader.ordinary != 0 {
		t.Fatalf("search reads %q, ordinary reads %d", reader.searches, reader.ordinary)
	}
	reader.denied = "cmd/hello/main.go"
	run(2, "", "rg: /hello/cmd/hello/main.go: Permission denied (os error 13)\n")
	if reader.ordinary != 0 {
		t.Fatal("retried a search miss or denial with an ordinary read")
	}

	// A wrapper without the optional capability still serves ordinary reads.
	reader.denied = ""
	ws.github.Provider = struct{ scm.Provider }{reader}
	run(0, "/hello/cmd/hello/main.go\n", "")
	if reader.ordinary != 2 {
		t.Fatalf("fallback used %d ordinary reads, want 2", reader.ordinary)
	}
}

// A recursive search that cannot use the repository's archive still works,
// without leaking provider diagnostics to the shell.
func TestGitHubArchiveRejectionIsSilent(t *testing.T) {
	useFakeGitHub(t)
	connect := connectGitHub
	connectGitHub = func(token string) (*gitHubConn, error) {
		conn, err := connect(token)
		if err == nil {
			conn.fetchArchive = func(context.Context, string, string) (snapshot.Archive, error) {
				return snapshot.Archive{}, errors.New("archive server unavailable")
			}
		}
		return conn, err
	}
	got := shellRun(t, "", "--state", statePath(t), "--github", "/hello="+helloRepo, "-c", "grep -rn 'func main' /hello; cat /hello/README.md")
	want(t, got, "/hello/cmd/hello/main.go:3:func main() {}\n# hello\n", 0)
	if got.stderr != "" {
		t.Fatalf("unexpected fallback diagnostic: %q", got.stderr)
	}
}

func TestGitHubMountRefs(t *testing.T) {
	f := useFakeGitHub(t)
	trunk := f.tip(t, "trunk")
	for _, c := range []struct{ ref, status string }{
		{"fix", "On branch fix"},
		{"v1.0", "HEAD detached at v1.0"},
		{trunk[:10], "HEAD detached at " + trunk[:12]},
		{trunk, "HEAD detached at " + trunk[:12]},
	} {
		got := shellRun(t, "", "--state", statePath(t), "--github", "/hello="+helloRepo+"@"+c.ref, "-c", "cd /hello && git status | head -n 1 && cat README.md")
		want(t, got, c.status+"\n# hello\n", 0)
	}
	wantError(t, shellRun(t, "", "--state", statePath(t), "--github", "/hello="+helloRepo+"@nope", "-c", "true"), 1,
		`mount /hello: github.com/octo/hello: no branch, tag or commit "nope"`)
	wantError(t, shellRun(t, "", "--state", statePath(t), "--github", "/x=octo/missing", "-c", "true"), 1,
		"mount /x: github.com/octo/missing: ")
}

func TestGitHubPersistence(t *testing.T) {
	f := useFakeGitHub(t)
	state := statePath(t)
	want(t, shellRun(t, "", "--state", state, "--github", "/hello="+helloRepo, "-c", "cd /hello && echo edited >> README.md"), "", 0)

	// Later runs need no flags, and the same flag is silent.
	got := shellRun(t, "", "--state", state, "-c", "pwd && git status --short")
	want(t, got, "/hello\n M README.md\n", 0)
	got = shellRun(t, "", "--state", state, "--github", "/hello="+helloRepo, "-c", "cat README.md")
	want(t, got, "# hello\nedited\n", 0)
	if got.stderr != "" {
		t.Fatalf("same flag: stderr %q", got.stderr)
	}
	got = shellRun(t, "", "--state", state, "--github", "/hello="+helloRepo+"@v1.0", "-c", "true")
	wantError(t, got, 0, "ignoring --github /hello=octo/hello@v1.0: the session mounts /hello from github.com/octo/hello. Run :reset to mount the new repository")

	// A new upstream commit is not pulled until :reset.
	if _, err := f.memory.Publish(context.Background(), helloRepo, "trunk", f.tip(t, "trunk"),
		[]scm.Change{{Path: "README.md", Data: []byte("# hello again\n")}}, "Update"); err != nil {
		t.Fatal(err)
	}
	want(t, shellRun(t, "", "--state", state, "-c", "git show HEAD:README.md"), "# hello\n", 0)
	got = shellRun(t, ":reset\npwd\ncat /hello/README.md\n", "--state", state)
	want(t, got, "/\n# hello again\n", 0)
	if !strings.Contains(got.stderr, "mounting /hello from github.com/octo/hello\n") {
		t.Fatalf("reset: stderr %q", got.stderr)
	}

	// Without the state file, the next run mounts the source again.
	if err := os.Remove(state); err != nil {
		t.Fatal(err)
	}
	want(t, shellRun(t, "", "--state", state, "-c", "cat /hello/README.md"), "# hello again\n", 0)

	// :reset with flags uses only this run's flags.
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"a": "1\n"})
	want(t, shellRun(t, ":reset\nls /\n", "--state", state, "--mount", "/local="+dir), "local\nscratch\ntmp\n", 0)
	want(t, shellRun(t, ":reset\nls /\n", "--state", state, "--github", "/h="+helloRepo+"@fix"), "h\nscratch\ntmp\n", 0)
}

func TestGitHubReadOnly(t *testing.T) {
	f := useFakeGitHub(t)
	state := statePath(t)
	before := f.tip(t, "trunk")
	edit := "cd /hello && echo more >> README.md && git diff | tail -n 1 && git add README.md && git commit -m more >/dev/null && git log --oneline | wc -l"
	want(t, shellRun(t, "", "--state", state, "--github", "/hello="+helloRepo, "-c", edit), "+more\n2\n", 0)
	got := shellRun(t, "", "--state", state, "-c", "git push")
	wantError(t, got, 1, "github.com/octo/hello is mounted read-only. Your commits stay in the workspace; run agentfs-shell with --allow-writes to push them to GitHub")
	if f.tip(t, "trunk") != before {
		t.Fatal("a read-only push moved trunk")
	}
	got = shellRun(t, "", "--state", state, "-c", "gh pr comment 1 --body hi")
	if got.code == 0 || !strings.Contains(got.stderr, "read-only") {
		t.Fatalf("gh pr comment: %+v", got)
	}
	if writes := f.writes(); len(writes) != 0 {
		t.Fatalf("read-only session wrote to GitHub: %+v", writes)
	}
	want(t, shellRun(t, "", "--state", state, "-c", "git status | sed -n 2p"), "Your branch is ahead of 'origin/trunk' by 1 commit.\n", 0)

	// --allow-writes allows both, and names the repositories.
	got = shellRun(t, "", "--state", state, "--allow-writes", "-c", "git push >/dev/null && gh pr comment 1 --body hi")
	wantError(t, got, 0, "agentfs-shell: --allow-writes: git push and gh commands can change octo/hello on GitHub\n")
	if f.tip(t, "trunk") == before {
		t.Fatal("push did not move trunk")
	}
	if len(f.writes()) != 1 {
		t.Fatalf("writes: %+v", f.writes())
	}
}

// stubGH puts a gh on PATH that prints output for gh auth token.
func stubGH(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

func TestGitHubToken(t *testing.T) {
	f := useFakeGitHub(t)
	ctx := context.Background()
	t.Setenv("GITHUB_TOKEN", "")
	if got := gitHubToken(ctx); got != "" {
		t.Fatalf("no token: %q", got)
	}
	stubGH(t, `[ "$1 $2" = "auth token" ] && echo gh-token && echo noise >&2`)
	if got := gitHubToken(ctx); got != "gh-token" {
		t.Fatalf("gh auth token: %q", got)
	}
	t.Setenv("GH_TOKEN", "gh-env-token")
	if got := gitHubToken(ctx); got != "gh-env-token" {
		t.Fatalf("GH_TOKEN: %q", got)
	}
	t.Setenv("GITHUB_TOKEN", "github-env-token")
	if got := gitHubToken(ctx); got != "github-env-token" {
		t.Fatalf("GITHUB_TOKEN: %q", got)
	}
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	stubGH(t, "echo 'not logged in' >&2; exit 1")
	if got := gitHubToken(ctx); got != "" {
		t.Fatalf("failed gh auth token: %q", got)
	}

	// The program uses gh's token, and never saves or prints it.
	stubGH(t, "echo "+fakegithub.Token)
	state := statePath(t)
	got := shellRun(t, "", "--state", state, "--github", "/hello="+helloRepo, "-c", "cd /hello && gh pr list | wc -l && gh auth status >/dev/null && git log -n 1 >/dev/null && gh api repos/octo/hello >/dev/null")
	want(t, got, "1\n", 0)
	if f.tokens[len(f.tokens)-1] != fakegithub.Token {
		t.Fatalf("connected with %q", f.tokens)
	}
	for _, name := range []string{state, state + remoteSuffix} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if name == state {
			// The state file is compressed, so search its protobuf message.
			decoder, err := zstd.NewReader(nil)
			if err != nil {
				t.Fatal(err)
			}
			data, err = decoder.DecodeAll(data, nil)
			decoder.Close()
			if err != nil {
				t.Fatal(err)
			}
		}
		if bytes.Contains(data, []byte(fakegithub.Token)) {
			t.Fatalf("%s holds the token", name)
		}
	}
	if strings.Contains(got.stdout+got.stderr, fakegithub.Token) {
		t.Fatalf("output shows the token: %+v", got)
	}

	// Without a token, GitHub mounts are anonymous, and pushing is refused.
	stubGH(t, "exit 1")
	got = shellRun(t, "", "--state", state, "-c", "cat /hello/README.md")
	wantError(t, got, 0, "no GitHub token found, so GitHub mounts use anonymous access, which GitHub limits to 60 requests an hour")
	if f.tokens[len(f.tokens)-1] != "" {
		t.Fatalf("connected with %q", f.tokens)
	}
	wantError(t, shellRun(t, "", "--state", state, "--allow-writes", "-c", "true"), 1, "--allow-writes needs a GitHub token. Set GITHUB_TOKEN or run gh auth login")
}

func TestGitHubFlagErrors(t *testing.T) {
	useFakeGitHub(t)
	dir := t.TempDir()
	for _, c := range []struct {
		args   []string
		stderr string
	}{
		{[]string{"--github", "octo/hello"}, "want PATH=OWNER/REPO[@REF]"},
		{[]string{"--github", "hello=octo/hello"}, "clean absolute path"},
		{[]string{"--github", "/h=hello"}, `"hello" is not a GitHub repository; want OWNER/REPO[@REF]`},
		{[]string{"--github", "/h=octo/hello/x"}, "is not a GitHub repository"},
		{[]string{"--github", "/h=../hello"}, "is not a GitHub repository"},
		{[]string{"--github", "/h=octo/hello@"}, `"" is not a valid branch, tag or commit`},
		{[]string{"--github", "/h=octo/hello@a b"}, "is not a valid branch, tag or commit"},
		{[]string{"--github", "/h=octo/hello", "--mount", "/h=" + dir}, "/h is mounted twice"},
		{[]string{"--mount", "/h=" + dir, "--github", "/h=octo/hello"}, "/h is mounted twice"},
	} {
		got := shellRun(t, "", append([]string{"--state", statePath(t), "-c", "true"}, c.args...)...)
		if got.code != 2 || !strings.Contains(got.stderr, c.stderr) {
			t.Errorf("%q: %+v, want exit 2 and stderr containing %q", c.args, got, c.stderr)
		}
	}
	// Overlapping mounts fail before anything is saved.
	state := statePath(t)
	wantError(t, shellRun(t, "", "--state", state, "--github", "/a="+helloRepo, "--mount", "/a/b="+dir, "-c", "true"), 1, "overlaps")
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Fatalf("state file created: %v", err)
	}
}
