package gh

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/internal/fakegithub"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/github"
	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/vfs"
)

// testEnv is a shell session with octo/hello mounted at /repo from a fake
// GitHub, and a non-forge mount at /plain. Every group's tests use it.
type testEnv struct {
	t        *testing.T
	server   *fakegithub.Server
	provider *github.Provider
	repo     *fakegithub.Repo
	engine   *shell.Engine
	state    *vfs.State
	config   Config
	ctx      context.Context
}

const testCommit = "0123456789abcdef0123456789abcdef01234567"

func newTestEnv(t *testing.T, configure ...func(*Config)) *testEnv {
	t.Helper()
	server := fakegithub.New(t)
	provider, err := github.New(server.APIURL, fakegithub.Token, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	e := &testEnv{t: t, server: server, provider: provider, ctx: context.Background()}
	e.repo = server.AddRepo("octo", "hello")
	e.config.Now = server.Now
	for _, c := range configure {
		c(&e.config)
	}
	e.engine = shell.New()
	Register(e.engine, e.config)
	e.state = vfs.NewState()
	e.state.Mounts["/repo"] = vfs.Mount{Provider: "github", Repository: "octo/hello", Commit: testCommit, Branch: "feature"}
	e.state.Mounts["/plain"] = vfs.Mount{Provider: "memory", Repository: "plain", Commit: testCommit, Branch: "main"}
	e.state.Cwd = "/repo"
	return e
}

// mount adds another fake repository mount.
func (e *testEnv) mount(root, owner, name string) *fakegithub.Repo {
	repo := e.server.AddRepo(owner, name)
	e.state.Mounts[root] = vfs.Mount{Provider: "github", Repository: owner + "/" + name, Commit: testCommit, Branch: "main"}
	return repo
}

func (e *testEnv) providers() map[string]scm.Provider {
	return map[string]scm.Provider{"github": e.provider, "memory": scm.NewMemory()}
}

// run executes a shell script from /repo and returns stdout, stderr and
// the status. Other session state (mount branches, files) persists.
func (e *testEnv) run(script string) (string, string, int) {
	e.t.Helper()
	e.state.Cwd = "/repo"
	return e.runContext(e.ctx, script)
}

func (e *testEnv) runContext(ctx context.Context, script string) (string, string, int) {
	e.t.Helper()
	fsys, err := vfs.Open(e.state, e.providers())
	if err != nil {
		e.t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code, err := e.engine.Run(ctx, fsys, script, &stdout, &stderr)
	if err != nil && ctx.Err() == nil {
		e.t.Fatalf("%s: %v", script, err)
	}
	return stdout.String(), stderr.String(), code
}

// expect runs script and checks its result. Output strings are compared
// exactly unless they start with "~", which checks containment.
func (e *testEnv) expect(script, wantOut, wantErr string, wantCode int) {
	e.t.Helper()
	stdout, stderr, code := e.run(script)
	if code != wantCode || !matches(stdout, wantOut) || !matches(stderr, wantErr) {
		e.t.Errorf("%s\n  status %d (want %d)\n  stdout %q\n  want   %q\n  stderr %q\n  want   %q",
			script, code, wantCode, stdout, wantOut, stderr, wantErr)
	}
}

func matches(got, want string) bool {
	if rest, ok := strings.CutPrefix(want, "~"); ok {
		return strings.Contains(got, rest)
	}
	return got == want
}

// withInvocation runs subsequent commands as one attempt of a service
// invocation prepared at preparedAt. retry marks a later attempt, which
// deduplicates writes.
func (e *testEnv) withInvocation(key string, preparedAt time.Time, retry bool) {
	e.ctx = scm.WithInvocation(context.Background(), scm.Invocation{Key: key, PreparedAt: preparedAt, Retry: retry})
}
