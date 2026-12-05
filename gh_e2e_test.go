package agentfs_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS"
	"github.com/Suhaibinator/AgentFS/internal/fakegithub"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/github"
	"github.com/Suhaibinator/AgentFS/session"
	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/shell/gh"
	"github.com/Suhaibinator/AgentFS/vfs"
)

// forgeRemote is a GitHub repository for end-to-end tests: Git content
// lives in an in-memory remote (the GitHub fake serves no Git objects) and
// the forge is the GitHub provider talking to the fake. Pushes move the
// fake's branch heads, and the heads of open pull requests, as GitHub does.
type forgeRemote struct {
	*scm.Memory
	forge  *github.Provider
	server *fakegithub.Server
}

func (r *forgeRemote) Forge() (scm.Forge, bool) { return r.forge, true }

func (r *forgeRemote) Publish(ctx context.Context, repo, branch, parent string, changes []scm.Change, message string) (string, error) {
	sha, err := r.Memory.Publish(ctx, repo, branch, parent, changes, message)
	if err != nil {
		return "", err
	}
	r.server.Lock()
	defer r.server.Unlock()
	fake := r.server.Repo(repo)
	fake.Branches[branch] = sha
	for _, p := range fake.Pulls {
		if p.State == "OPEN" && p.Head == branch && !p.IsCrossRepository(fake) {
			p.HeadSHA = sha
		}
	}
	return sha, nil
}

// ghSession is a host running the AgentFS service with gh registered over
// one mounted GitHub repository, octo/hello at /repo.
type ghSession struct {
	t      *testing.T
	server *fakegithub.Server
	fake   *fakegithub.Repo
	remote *forgeRemote
	store  *session.Memory
	scope  session.Scope
	config gh.Config
	keys   int
}

const (
	buggyCalc = "package calc\n\nfunc Sum(a, b int) int { return a + b + 1 }\n"
	fixedCalc = "package calc\n\nfunc Sum(a, b int) int { return a + b }\n"
)

func newGHSession(t *testing.T, config gh.Config) *ghSession {
	t.Helper()
	ctx := context.Background()
	server := fakegithub.New(t)
	server.SetNow(time.Now().UTC())
	provider, err := github.New(server.APIURL, fakegithub.Token, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.WithActionsLogs(github.LogConfig{
		RedirectOrigins: []string{"https://" + fakegithub.LogHost}, DownloadClient: server.LogClient(),
	}); err != nil {
		t.Fatal(err)
	}
	remote := &forgeRemote{Memory: scm.NewMemory(), forge: provider, server: server}
	const repo = "octo/hello"
	main, err := remote.Seed(repo, "main", map[string][]byte{
		"README.md": []byte("# hello\n"), "calc/calc.go": []byte("package calc\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, branch := range []string{"fix-sum", "docs"} {
		if err := remote.CreateBranch(repo, branch, main); err != nil {
			t.Fatal(err)
		}
	}
	server.Lock()
	fake := server.AddRepo("octo", "hello")
	fake.Branches = map[string]string{"main": main, "fix-sum": main, "docs": main}
	fake.Workflows = []*fakegithub.Workflow{{ID: 5, Name: "CI", Path: ".github/workflows/ci.yml", State: "active"}}
	server.Unlock()
	// The pull request's branch adds Sum with an off-by-one bug.
	head, err := remote.Publish(ctx, repo, "fix-sum", main, []scm.Change{{Path: "calc/calc.go", Data: []byte(buggyCalc), Mode: 0o644}}, "Add Sum")
	if err != nil {
		t.Fatal(err)
	}

	server.Lock()
	pull := server.AddPull(fake, "fix-sum", "Add Sum", "Adds calc.Sum.")
	pull.Files = []fakegithub.PullFile{{Path: "calc/calc.go", Additions: 2, Deletions: 0, Status: "modified"}}
	pull.Diff = "diff --git a/calc/calc.go b/calc/calc.go\n--- a/calc/calc.go\n+++ b/calc/calc.go\n@@ -1 +1,3 @@\n package calc\n+\n+func Sum(a, b int) int { return a + b + 1 }\n"
	start := server.Now().Add(-10 * time.Minute)
	end := start.Add(90 * time.Second)
	server.AddCheck(fake, head, fakegithub.Check{Name: "test", Workflow: "CI", Event: "pull_request", Status: "COMPLETED",
		Conclusion: "FAILURE", URL: "https://github.com/octo/hello/actions/runs/77/job/701", StartedAt: &start, CompletedAt: &end})
	server.AddCheck(fake, head, fakegithub.Check{Name: "lint", Workflow: "CI", Event: "pull_request", Status: "COMPLETED",
		Conclusion: "SUCCESS", URL: "https://github.com/octo/hello/actions/runs/77/job/702", StartedAt: &start, CompletedAt: &end})
	fake.AddRun(&fakegithub.Run{
		ID: 77, WorkflowID: 5, Name: "CI", DisplayTitle: "Add Sum", HeadBranch: "fix-sum", HeadSHA: head, Event: "pull_request",
		Status: "completed", Conclusion: "failure", Number: 12, Actor: "monalisa", HeadCommitMessage: "Add Sum",
		CreatedAt: start, UpdatedAt: end, StartedAt: start, URL: "https://github.com/octo/hello/actions/runs/77",
		Jobs: []*fakegithub.Job{
			{ID: 702, Name: "lint", Status: "completed", Conclusion: "success", StartedAt: start, CompletedAt: end,
				Steps:    []fakegithub.Step{{Name: "go vet", Number: 1, Status: "completed", Conclusion: "success"}},
				StepLogs: map[int]string{1: "ok\n"}, URL: "https://github.com/octo/hello/actions/runs/77/job/702"},
			{ID: 701, Name: "test", Status: "completed", Conclusion: "failure", StartedAt: start, CompletedAt: end,
				Steps: []fakegithub.Step{
					{Name: "checkout", Number: 1, Status: "completed", Conclusion: "success"},
					{Name: "go test", Number: 2, Status: "completed", Conclusion: "failure"},
				},
				StepLogs: map[int]string{
					1: "checked out\n",
					2: "--- FAIL: TestSum (0.00s)\n    calc_test.go:6: Sum(2, 3) = 6, want 5\nFAIL\n",
				},
				URL: "https://github.com/octo/hello/actions/runs/77/job/701"},
		},
	})
	server.Unlock()

	return &ghSession{t: t, server: server, fake: fake, remote: remote, store: session.NewMemory(),
		scope: session.Scope{OwnerID: 1, SessionID: 1}, config: config}
}

// worker is one service process. interrupt makes it lose its output write,
// as a worker that dies after its command ran but before its receipt was
// stored does.
func (s *ghSession) worker(interrupt bool) *agentfs.Service {
	engine := shell.New()
	gh.Register(engine, s.config)
	var attachments session.Attachments = s.store
	if interrupt {
		attachments = &interruptedAttachments{Attachments: s.store, interrupt: true}
	}
	return &agentfs.Service{
		Heads: s.store, Attachments: attachments, Shell: engine,
		Providers: func(context.Context, session.Scope) (map[string]scm.Provider, error) {
			return map[string]scm.Provider{"github": s.remote}, nil
		},
		InitialState: func(ctx context.Context, _ session.Scope) (*vfs.State, error) {
			pin, err := s.remote.Resolve(ctx, "octo/hello", "main")
			state := vfs.NewState()
			state.Mounts["/repo"] = vfs.Mount{Provider: "github", Repository: "octo/hello", Commit: pin, Branch: "main"}
			state.Cwd = "/repo"
			return state, err
		},
	}
}

// exec runs one tool call under a fresh invocation key.
func (s *ghSession) exec(command string) agentfs.Result {
	s.t.Helper()
	s.keys++
	return execRequest(s.t, s.worker(false), s.scope, fmt.Sprintf("call-%d", s.keys), agentfs.Request{Command: command})
}

// expect runs command and checks its exit status and combined output. A
// want starting with "~" only needs to be contained in the output.
func (s *ghSession) expect(command string, wantCode int, want string) string {
	s.t.Helper()
	result := s.exec(command)
	if result.HasMore {
		s.t.Fatalf("%s: output truncated: %+v", command, result)
	}
	ok := result.Output == want
	if rest, found := strings.CutPrefix(want, "~"); found {
		ok = strings.Contains(result.Output, rest)
	}
	if result.ExitCode != wantCode || !ok {
		s.t.Errorf("%s\n  exit %d (want %d)\n  output %q\n  want   %q", command, result.ExitCode, wantCode, result.Output, want)
	}
	return result.Output
}

// TestGHAgentSessionEndToEnd plays a realistic agent session through the
// service: investigate a pull request with failing CI, read the failed
// logs, push a fix with git, report back on the pull request, then open a
// second pull request whose first attempt dies after GitHub accepted it.
func TestGHAgentSessionEndToEnd(t *testing.T) {
	s := newGHSession(t, gh.Config{})
	prURL := s.server.WebURL("octo/hello/pull/1")

	// Investigate.
	s.expect("gh pr list", 0, "1\tAdd Sum\tfix-sum\tOPEN\t"+s.fake.Pulls[1].CreatedAt.UTC().Format(time.RFC3339)+"\n")
	view := s.expect("gh pr view 1", 0, "~title:\tAdd Sum\nstate:\tOPEN\nauthor:\tmonalisa (Mona Lisa Octocat)\n")
	if !strings.Contains(view, "url:\t"+prURL+"\n") || !strings.HasSuffix(view, "--\nAdds calc.Sum.\n") {
		t.Errorf("pr view = %q", view)
	}
	s.expect("gh pr diff 1 --name-only", 0, "calc/calc.go\n")
	s.expect("gh pr checks 1", 1, "test\tfail\t1m30s\thttps://github.com/octo/hello/actions/runs/77/job/701\t\n"+
		"lint\tpass\t1m30s\thttps://github.com/octo/hello/actions/runs/77/job/702\t\n")
	s.expect("gh pr checks 1 --json name,bucket --jq '.[] | select(.bucket == \"fail\") | .name'", 0, "test\n")
	s.expect("gh run list --branch fix-sum --json databaseId,conclusion,workflowName", 0,
		`[{"conclusion":"failure","databaseId":77,"workflowName":"CI"}]`+"\n")
	s.expect("gh run view 77", 0, "~JOBS\n✓ lint in 1m30s (ID 702)\nX test in 1m30s (ID 701)\n  ✓ checkout\n  X go test\n")
	s.expect("gh run view 77 --exit-status", 1, "~To see what failed, try: gh run view 77 --log-failed\n")
	s.expect("gh run view 77 --log-failed", 0,
		"test\tgo test\t--- FAIL: TestSum (0.00s)\ntest\tgo test\t    calc_test.go:6: Sum(2, 3) = 6, want 5\ntest\tgo test\tFAIL\n")
	s.expect("gh api 'repos/{owner}/{repo}/pulls/1' --jq .head.ref", 0, "fix-sum\n")

	// Fix: check out the pull request, edit, commit and push with git.
	s.expect("gh pr checkout 1", 0, "Switched to branch 'fix-sum'\nYour branch is up to date with 'origin/fix-sum'.\n")
	s.expect("cat calc/calc.go", 0, buggyCalc)
	s.expect("printf 'package calc\\n\\nfunc Sum(a, b int) int { return a + b }\\n' > calc/calc.go && git add calc/calc.go && git commit -m 'Fix off-by-one in Sum'", 0, "~Fix off-by-one in Sum")
	// Commenting does not need the local commit to be pushed.
	s.expect("gh pr comment 1 --body 'Fixed in the next push'", 0, "~"+prURL+"#issuecomment-")
	s.expect("git push", 0, "~to fix-sum\n")
	tip, err := s.remote.Resolve(context.Background(), "octo/hello", "fix-sum")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := s.remote.ReadFile(context.Background(), "octo/hello", tip, "calc/calc.go"); string(got) != fixedCalc {
		t.Fatalf("pushed calc.go = %q", got)
	}
	// CI reruns on the new head and passes.
	s.server.Lock()
	now := s.server.Now()
	s.server.AddCheck(s.fake, tip, fakegithub.Check{Name: "test", Workflow: "CI", Status: "COMPLETED", Conclusion: "SUCCESS",
		URL: "https://github.com/octo/hello/actions/runs/78/job/801", StartedAt: &now, CompletedAt: &now})
	s.server.Unlock()
	s.expect("gh pr checks", 0, "test\tpass\t0\thttps://github.com/octo/hello/actions/runs/78/job/801\t\n")
	s.expect("gh pr comment --body 'CI is green now.'", 0, "~"+prURL+"#issuecomment-")
	s.expect("gh pr view --json comments --jq '.comments[].body'", 0, "Fixed in the next push\nCI is green now.\n")
	s.expect("gh pr review --comment --body 'Self-review: fix verified locally.'", 0, "") // silent without a terminal, as in gh
	s.expect("gh pr view --json reviews --jq '.reviews[] | [.state, .body] | @tsv'", 0, "COMMENTED\tSelf-review: fix verified locally.\n")

	// Open a second pull request from the docs branch.
	s.expect("git checkout docs && printf 'Run go test ./...\\n' >> README.md && git add README.md && git commit -m 'Document tests'", 0, "~Document tests")
	s.expect("gh pr create --title 'Document tests' --body 'Adds a testing note.'", 1,
		"aborted: the mount at /repo has 1 unpushed local commit on branch \"docs\" that GitHub does not have yet; run `git push` first\n")
	s.expect("git push", 0, "~to docs\n")

	// The first attempt's worker dies after GitHub created the pull request
	// and before the receipt was stored; the host retries the same key.
	create := agentfs.Request{Command: "gh pr create --title 'Document tests' --body 'Adds a testing note.' --label docs"}
	s.server.Lock()
	s.server.DefineLabel(s.fake, "docs", "0075ca", "Documentation")
	s.server.Unlock()
	if _, err := s.worker(true).Exec(context.Background(), s.scope, "create-docs", create); err == nil {
		t.Fatal("expected the first attempt to lose its receipt")
	}
	if n := len(s.fake.Pulls); n != 2 {
		t.Fatalf("pull requests after first attempt = %d", n)
	}
	retry := execRequest(t, s.worker(false), s.scope, "create-docs", create)
	if want := s.server.WebURL("octo/hello/pull/2") + "\n"; retry.ExitCode != 0 || retry.Output != want {
		t.Fatalf("retry = %+v, want %q", retry, want)
	}
	if n := len(s.fake.Pulls); n != 2 {
		t.Fatalf("retry created another pull request: %d", n)
	}
	if p := s.fake.Pulls[2]; p.Head != "docs" || p.Base != "main" || p.Title != "Document tests" || len(p.Labels) != 1 {
		t.Fatalf("created %+v", p)
	}
	// Replaying a stored receipt does not run the command again.
	before := len(s.server.Requests())
	if again := execRequest(t, s.worker(false), s.scope, "create-docs", create); again.Output != retry.Output {
		t.Fatalf("replay = %+v", again)
	}
	if after := len(s.server.Requests()); after != before {
		t.Fatalf("replay sent %d requests", after-before)
	}
	// A new invocation is a new create, which gh refuses.
	s.expect(create.Command, 1, "~a pull request for branch \"docs\" into branch \"main\" already exists:\n"+s.server.WebURL("octo/hello/pull/2")+"\n")
	s.expect("gh pr status", 0, "~#2  Document tests [docs]\n")
}

// TestGHCommandSurfaceThroughService runs every supported gh command
// through the service against the GitHub fake, with the host enabling the
// gated operations, and checks that unsupported forms fail loudly.
func TestGHCommandSurfaceThroughService(t *testing.T) {
	s := newGHSession(t, gh.Config{Enable: []string{"pr merge", "pr close", "pr reopen", "issue close", "issue reopen"}})
	s.server.Lock()
	s.server.DefineLabel(s.fake, "bug", "d73a4a", "Something isn't working")
	s.server.Unlock()
	prURL := s.server.WebURL("octo/hello/pull/1")
	issueURL := s.server.WebURL("octo/hello/issues/2")
	for _, step := range []struct {
		command string
		code    int
		want    string
	}{
		{"gh version", 0, "gh version 2.106.1 (AgentFS native implementation; a subset of GitHub CLI 2.106.1)\n"},
		{"gh --version", 0, "gh version 2.106.1 (AgentFS native implementation; a subset of GitHub CLI 2.106.1)\n"},
		{"gh help", 0, "~AVAILABLE COMMANDS\n  pr:      Manage pull requests\n"},
		{"gh pr --help", 0, "~USAGE\n  gh pr <command> [flags]"},
		{"gh auth status", 0, "github.com\n  ✓ Logged in to github.com account monalisa (AgentFS: token)\n  - Active account: true\n  - Git operations protocol: https\n"},
		{"gh repo view --json nameWithOwner,defaultBranchRef --jq '.nameWithOwner + \" \" + .defaultBranchRef.name'", 0, "octo/hello main\n"},
		{"gh repo view", 0, "name:\tocto/hello\ndescription:\t\n"},

		{"gh pr list --state all --json number,title --template '{{range .}}{{tablerow .number .title}}{{end}}'", 0, "1  Add Sum\n"},
		{"gh pr list --search 'repo:other/secret'", 1, "search qualifier \"repo:\" is not allowed: searches are limited to the current repository\n"},
		{"gh pr view 1 --json number,headRefName", 0, `{"headRefName":"fix-sum","number":1}` + "\n"},
		{"gh pr view " + prURL + " --json number --jq .number", 0, "1\n"},
		{"gh pr diff 1", 0, "~+func Sum(a, b int) int { return a + b + 1 }\n"},
		{"gh pr checks 1 --json name --jq 'map(.name) | join(\",\")'", 0, "test,lint\n"},
		{"gh pr status", 0, "~Created by you\n  #1  Add Sum [fix-sum]\n  × 1/2 checks failing\n"},
		{"gh pr edit 1 --add-label bug --body 'Adds calc.Sum with tests.'", 0, prURL + "\n"},
		{"gh pr ready 1 --undo", 0, "✓ Pull request octo/hello#1 is converted to \"draft\"\n"},
		{"gh pr view 1 --json isDraft,labels --jq '[.isDraft, (.labels | map(.name))]' ", 0, "[true,[\"bug\"]]\n"},
		{"gh pr ready 1", 0, "✓ Pull request octo/hello#1 is marked as \"ready for review\"\n"},
		{"gh pr comment 1 --body-file - <<'EOF'\nLooks good.\nEOF", 0, "~" + prURL + "#issuecomment-"},
		{"gh pr view 1 --json comments --jq '.comments[-1].body'", 0, "Looks good.\n\n"},
		{"gh pr review 1 --approve --body 'Ship it'", 1, "failed to create review: GraphQL: Review Can not approve your own pull request (addPullRequestReview)\n"},
		{"gh pr review 1 --comment --body 'Ship it'", 0, ""},
		{"gh pr close 1", 0, "✓ Closed pull request octo/hello#1 (Add Sum)\n"},
		{"gh pr reopen 1", 0, "✓ Reopened pull request octo/hello#1 (Add Sum)\n"},
		{"gh pr merge 1 --squash", 0, ""},
		{"gh pr view 1 --json state --jq .state", 0, "MERGED\n"},
		{"gh pr merge 1 --squash --delete-branch", 1, "gh pr merge --delete-branch is not allowed: the host has not enabled it for this session\n"},
		{"gh pr create", 1, "~must provide `--title` and `--body` (or `--fill` or `fill-first` or `--fillverbose`) when not running interactively\n\nUsage:  gh pr create [flags]\n"},
		{"gh pr create --web", 1, "--web is not supported in AgentFS because there is no browser; omit --web to print the result\n"},
		{"gh pr checkout 1", 0, "Switched to branch 'fix-sum'\nYour branch is up to date with 'origin/fix-sum'.\n"},

		{"gh issue create --title 'Sum overflows' --body 'Large inputs overflow.'", 0, issueURL + "\n"},
		{"gh issue list", 0, "~2\tOPEN\tSum overflows\t"},
		{"gh issue view 2 --json title,state --jq '.title + \":\" + .state'", 0, "Sum overflows:OPEN\n"},
		{"gh issue comment 2 --body 'Confirmed.'", 0, "~" + issueURL + "#issuecomment-"},
		{"mkdir -p /scratch && printf 'Seen on 1.21 too.' > /scratch/note.md && gh issue comment 2 --body-file /scratch/note.md", 0, "~" + issueURL + "#issuecomment-"},
		{"gh issue view 2 --json comments --jq '.comments[-1].body'", 0, "Seen on 1.21 too.\n"},
		{"gh issue view 2 --comments", 0, "~author:\tmonalisa\nassociation:\tnone\nedited:\tfalse\nstatus:\tnone\n--\nConfirmed.\n--\n"},
		{"gh issue close 2 --reason 'not planned'", 0, "✓ Closed issue octo/hello#2 (Sum overflows)\n"},
		{"gh issue reopen 2", 0, "✓ Reopened issue octo/hello#2 (Sum overflows)\n"},
		{"gh issue list --search 'is:open,repo:other/secret'", 1, "search qualifier \"repo:\" is not allowed: searches are limited to the current repository\n"},

		{"gh run list --limit 1", 0, "~completed\tfailure\tAdd Sum\tCI\tfix-sum\tpull_request\t77\t"},
		{"gh run view 77 --log --job 702", 0, "lint\tgo vet\tok\n"},
		{"gh api repos/octo/hello/actions/runs/77 --jq .conclusion", 0, "failure\n"},
		{"gh api -X POST repos/octo/hello/issues", 1, "gh api only sends GET requests in AgentFS; method POST is not allowed\n"},
		{"gh api graphql -f query=x", 1, "~-f/--raw-field and -F/--field make a POST request unless -X GET is given"},
		{"gh api user", 1, "gh api in AgentFS can only read repository paths such as repos/{owner}/{repo}/pulls; \"user\" is not one\n"},

		{"gh auth token", 1, "gh auth token is not supported in AgentFS: credentials are never exposed to the session; run `gh help` for the supported commands\n"},
		{"gh release list", 1, "gh release is not supported in AgentFS; run `gh help` for the supported commands\n"},
		{"gh pr frobnicate", 1, "~unknown command \"frobnicate\" for \"gh pr\""},
		{"gh pr list --bogus", 1, "~unknown flag: --bogus"},
		{"gh pr list --jq '[range(1e9)]' --json number", 1, "jq expression exceeded the limit of 2000000 evaluation steps\n"},
	} {
		s.expect(step.command, step.code, step.want)
	}
}

// TestGHReadOnlyHostThroughService checks that a read-only host refuses
// writes before any request reaches GitHub.
func TestGHReadOnlyHostThroughService(t *testing.T) {
	s := newGHSession(t, gh.Config{ReadOnly: true})
	s.expect("gh pr view 1 --json title --jq .title", 0, "Add Sum\n")
	s.server.ResetRequests()
	for _, command := range []string{
		"gh pr comment 1 --body hi", "gh pr create --title t --body b --head fix-sum",
		"gh issue create --title t --body b", "gh pr merge 1 --merge",
	} {
		s.expect(command, 1, "~is not allowed: the host has made GitHub read-only for this session\n")
	}
	if writes := s.server.Writes(); len(writes) != 0 {
		t.Fatalf("read-only host sent writes: %+v", writes)
	}
}
