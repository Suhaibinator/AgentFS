package gh

// Owner: G2 (pr-write). Expected output follows GitHub CLI v2.106.1 without
// a terminal (MIT License, Copyright (c) 2019 GitHub Inc.; see the
// pkg/cmd/pr/*/..._test.go expectations in github.com/cli/cli).

import (
	"bytes"
	"context"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/internal/fakegithub"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/github"
	"github.com/Suhaibinator/AgentFS/vfs"
)

const prURL = "https://github.com/octo/hello/pull/1"

// newWriteEnv is newTestEnv with a pushed "feature" branch, a label, a
// milestone, another user and a team.
func newWriteEnv(t *testing.T, configure ...func(*Config)) *testEnv {
	t.Helper()
	e := newTestEnv(t, configure...)
	e.repo.Branches["feature"] = strings.Repeat("b", 40)
	e.server.DefineLabel(e.repo, "bug", "d73a4a", "Something isn't working")
	e.server.DefineLabel(e.repo, "docs", "0075ca", "")
	e.server.DefineMilestone(e.repo, "v1")
	e.server.AddUser("hubot", "Hubot")
	e.server.DefineTeam("octo", "core", "Core")
	return e
}

func enable(ops ...string) func(*Config) {
	return func(c *Config) { c.Enable = append(c.Enable, ops...) }
}

func (e *testEnv) pull(n int) *fakegithub.Pull {
	e.t.Helper()
	p := e.repo.Pulls[n]
	if p == nil {
		e.t.Fatalf("no pull request #%d", n)
	}
	return p
}

func (e *testEnv) setBranch(root, branch string) {
	m := e.state.Mounts[root]
	m.Branch = branch
	e.state.Mounts[root] = m
}

// writes returns the GraphQL mutations and REST writes recorded since the
// last reset.
func (e *testEnv) writes() []string {
	var out []string
	for _, r := range e.server.Writes() {
		if r.Operation != "" {
			out = append(out, r.Operation)
		} else {
			out = append(out, r.Method+" "+r.Path)
		}
	}
	return out
}

func (e *testEnv) expectWrites(want ...string) {
	e.t.Helper()
	if got := e.writes(); !slices.Equal(got, want) {
		e.t.Errorf("writes = %q, want %q", got, want)
	}
	e.server.ResetRequests()
}

// branchProvider serves branch listing and resolution from the fake model,
// which the GitHub fake does not route, so that git checkout can switch the
// mount.
type branchProvider struct {
	*github.Provider
	server *fakegithub.Server
}

func (p branchProvider) Branches(_ context.Context, repo string) ([]string, error) {
	p.server.Lock()
	defer p.server.Unlock()
	var out []string
	for name := range p.server.Repo(repo).Branches {
		out = append(out, name)
	}
	slices.Sort(out)
	return out, nil
}

func (p branchProvider) Resolve(_ context.Context, repo, ref string) (string, error) {
	p.server.Lock()
	defer p.server.Unlock()
	// Git checkout resolves qualified refs; the fake model has branches only.
	if strings.HasPrefix(ref, "refs/tags/") {
		return "", fs.ErrNotExist
	}
	id, ok := p.server.Repo(repo).Branches[strings.TrimPrefix(ref, "refs/heads/")]
	if !ok {
		return "", fs.ErrNotExist
	}
	return id, nil
}

// runSwitching runs script with a provider that can switch branches.
func (e *testEnv) runSwitching(script string) (string, string, int) {
	e.t.Helper()
	e.state.Cwd = "/repo"
	fsys, err := vfs.Open(e.state, map[string]scm.Provider{
		"github": branchProvider{e.provider, e.server}, "memory": scm.NewMemory(),
	})
	if err != nil {
		e.t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code, err := e.engine.Run(e.ctx, fsys, script, &stdout, &stderr)
	if err != nil {
		e.t.Fatalf("%s: %v", script, err)
	}
	return stdout.String(), stderr.String(), code
}

func (e *testEnv) expectSwitching(script, wantOut, wantErr string, wantCode int) {
	e.t.Helper()
	stdout, stderr, code := e.runSwitching(script)
	if code != wantCode || !matches(stdout, wantOut) || !matches(stderr, wantErr) {
		e.t.Errorf("%s\n  status %d (want %d)\n  stdout %q\n  want   %q\n  stderr %q\n  want   %q",
			script, code, wantCode, stdout, wantOut, stderr, wantErr)
	}
}

func TestPRCreate(t *testing.T) {
	e := newWriteEnv(t)
	e.expect("gh pr create -t 'Add feature' -b 'It works' -l bug -l docs -a @me -r hubot,octo/core -m v1 -d",
		prURL+"\n", "", 0)
	p := e.pull(1)
	if p.Title != "Add feature" || p.Body != "It works" || p.Head != "feature" || p.Base != "main" || !p.Draft ||
		!slices.Equal(p.Labels, []string{"bug", "docs"}) || !slices.Equal(p.Assignees, []string{"monalisa"}) ||
		!slices.Equal(p.ReviewRequests, []string{"hubot", "octo/core"}) || p.Milestone != "v1" || !p.MaintainerCanModify {
		t.Errorf("created %+v", p)
	}
	e.server.ResetRequests()

	// A second create for the same branch reports the existing pull request.
	e.expect("gh pr create -t 'Add feature' -b 'It works'", "",
		"a pull request for branch \"feature\" into branch \"main\" already exists:\n"+prURL+"\n", 1)
	e.expectWrites()
}

func TestPRCreateOptions(t *testing.T) {
	e := newWriteEnv(t)
	e.repo.Branches["develop"] = strings.Repeat("c", 40)
	e.repo.Branches["other"] = strings.Repeat("d", 40)
	e.expect("gh pr create -t T -b B --base develop --head other --no-maintainer-edit", prURL+"\n", "", 0)
	if p := e.pull(1); p.Base != "develop" || p.Head != "other" || p.MaintainerCanModify || p.Draft {
		t.Errorf("created %+v", p)
	}
	e.expect("gh pr create -t T2 -b B -H octo:develop", "https://github.com/octo/hello/pull/2\n", "", 0)
	if p := e.pull(2); p.Head != "develop" {
		t.Errorf("head %q", p.Head)
	}
	// Bodies come from the virtual filesystem or standard input.
	e.repo.Branches["f3"] = strings.Repeat("3", 40)
	e.repo.Branches["f4"] = strings.Repeat("4", 40)
	e.expect("printf 'From a file\\n' > /repo/body.md; gh pr create -t T3 -F body.md -H f3", "https://github.com/octo/hello/pull/3\n", "", 0)
	e.expect("echo piped | gh pr create -t T4 --body-file - -H f4", "https://github.com/octo/hello/pull/4\n", "", 0)
	if e.pull(3).Body != "From a file\n" || e.pull(4).Body != "piped\n" {
		t.Errorf("bodies %q %q", e.pull(3).Body, e.pull(4).Body)
	}
	e.expect("gh pr create -t T -F /repo/missing.md", "", "open /repo/missing.md: no such file or directory\n", 1)
	// -R selects the repository; the head still defaults to the mount's
	// branch when the mount holds that repository.
	e.repo.Branches["f5"] = strings.Repeat("5", 40)
	e.expect("gh pr create -R octo/hello -t T5 -b B -H f5", "https://github.com/octo/hello/pull/5\n", "", 0)
	e.expect("cd /plain && gh pr create -R octo/hello -t T -b B", "",
		"could not determine the current branch: the current directory is not a mount of octo/hello; pass --head BRANCH\n", 1)
}

func TestPRCreateValidation(t *testing.T) {
	e := newWriteEnv(t)
	usage := "\n\nUsage:  gh pr create [flags]\n"
	for _, c := range []struct{ script, stderr string }{
		{"gh pr create", "~must provide `--title` and `--body` (or `--fill` or `fill-first` or `--fillverbose`) when not running interactively" + usage},
		{"gh pr create -t T", "~must provide `--title` and `--body` (or `--fill` or `fill-first` or `--fillverbose`) when not running interactively" + usage},
		{"gh pr create -b B", "~must provide `--title`"},
		{"gh pr create --recover x", "~`--recover` only supported when running interactively" + usage},
		{"gh pr create --fill --fill-first", "~`--fill` is not supported with `--fill-first`" + usage},
		{"gh pr create --fill-verbose --fill-first", "~`--fill-verbose` is not supported with `--fill-first`" + usage},
		{"gh pr create --fill-verbose --fill", "~`--fill-verbose` is not supported with `--fill`" + usage},
		{"gh pr create -T tmpl.md -b B -t T", "~`--template` is not supported when using `--body` or `--body-file`" + usage},
		{"gh pr create extra", "~unknown argument \"extra\""},
		{"gh pr create --bogus", "~unknown flag: --bogus"},
		{"gh pr create -t T -b B --web", "--web is not supported in AgentFS because there is no browser; omit --web to print the result\n"},
		{"gh pr create -t T -b B --editor", "~--editor is not supported in AgentFS"},
		{"gh pr create -t T -b B --attach a.png", "--attach is not supported in AgentFS: uploading files is not available\n"},
		{"gh pr create --fill -T tmpl.md", "--template is not supported in AgentFS; pass the body with --body or --body-file\n"},
		{"gh pr create -t T -b B -p Roadmap", "--project is not supported in AgentFS\n"},
		{"gh pr create -t T -b B -r @copilot", "@copilot is not supported in AgentFS\n"},
		{"gh pr create -t T -b B -H evil:feature", "--head evil:feature names a branch in a fork; pull requests from forks are not supported in AgentFS. Push the branch to octo/hello and pass --head BRANCH\n"},
		{"gh pr create -t T -b B -H a:b:c", "invalid qualified head ref format 'a:b:c'\n"},
		{"gh pr create -t T -b B -H main", "head branch \"main\" is the same as base branch \"main\", cannot create a pull request\n"},
		{"gh pr create -t T -b B -B feature", "head branch \"feature\" is the same as base branch \"feature\", cannot create a pull request\n"},
		{"gh pr create -t '' -b B", "pull request title must not be blank\n"},
		{"gh pr create -t T -b B -l nope", "could not add label: 'nope' not found\n"},
		{"gh pr create -t T -b B -m v9", "could not add to milestone 'v9': 'v9' not found\n"},
		{"gh pr create -t T -b B -R evil/repo", "~evil/repo"},
		{"cd /plain && gh pr create -t T -b B", "~"},
	} {
		e.expect(c.script, "", c.stderr, 1)
	}
	e.expectWrites()
	if len(e.repo.Pulls) != 0 {
		t.Errorf("pull requests created: %d", len(e.repo.Pulls))
	}

	// A missing head branch fails in the API, as gh does.
	e.expect("gh pr create -t T -b B -H nobranch", "",
		"pull request create failed: GraphQL: Head sha can't be blank, Head ref must be a branch (createPullRequest)\n", 1)
	e.server.ResetRequests()

	// A detached mount has no branch to propose.
	e.setBranch("/repo", "")
	e.expect("gh pr create -t T -b B", "", "could not determine the current branch: the mount at /repo is not on a branch; pass --head BRANCH\n", 1)
}

func TestPRCreateRefusesUnpushedCommits(t *testing.T) {
	e := newWriteEnv(t)
	e.state.Pending["/repo"] = []vfs.LocalCommit{{ID: "1", Message: "wip"}, {ID: "2", Message: "more"}}
	e.expect("gh pr create -t T -b B", "",
		"aborted: the mount at /repo has 2 unpushed local commits on branch \"feature\" that GitHub does not have yet; run `git push` first\n", 1)
	e.expect("gh pr create -t T -b B -H feature --dry-run", "", "~run `git push` first", 1)
	e.expectWrites()
	// Another branch is not affected by the mount's pending commits.
	e.repo.Branches["other"] = strings.Repeat("d", 40)
	e.expect("gh pr create -t T -b B -H other", prURL+"\n", "", 0)
}

func TestPRCreateDryRunAndFill(t *testing.T) {
	e := newWriteEnv(t)
	e.server.SetCompare(e.repo, "main", "feature",
		fakegithub.CompareCommit{SHA: "c1", Message: "First commit\n\nDetails here\nand here"},
		fakegithub.CompareCommit{SHA: "c2", Message: "Second"})
	header := "Would have created a Pull Request with:\n"
	e.expect("gh pr create -t T -b B --dry-run -l bug,docs -r hubot -a @me -m v1 -d",
		header+"title:\tT\ndraft:\ttrue\nbase:\tmain\nhead:\tfeature\nlabels:\tbug, docs\nreviewers:\thubot\n"+
			"assignees:\tmonalisa\nmilestones:\tv1\nmaintainerCanModify:\ttrue\nbody:\nB\n", "", 0)
	e.expect("gh pr create -t T -b '' --dry-run --no-maintainer-edit",
		header+"title:\tT\ndraft:\tfalse\nbase:\tmain\nhead:\tfeature\nmaintainerCanModify:\tfalse\nbody:\n", "", 0)
	e.expect("gh pr create --fill --dry-run",
		header+"title:\tfeature\ndraft:\tfalse\nbase:\tmain\nhead:\tfeature\nmaintainerCanModify:\ttrue\nbody:\n"+
			"- **First commit**\n- **Second**\n\n", "", 0)
	e.expect("gh pr create --fill-verbose --dry-run",
		header+"title:\tfeature\ndraft:\tfalse\nbase:\tmain\nhead:\tfeature\nmaintainerCanModify:\ttrue\nbody:\n"+
			"- **First commit**\n  Details here\n  and here\n  \n\n- **Second**\n  \n", "", 0)
	e.expect("gh pr create --fill-first --dry-run",
		header+"title:\tFirst commit\ndraft:\tfalse\nbase:\tmain\nhead:\tfeature\nmaintainerCanModify:\ttrue\nbody:\n"+
			"Details here\nand here\n\n", "", 0)
	e.expect("gh pr create --fill -t Mine --dry-run", "~title:\tMine\n", "", 0)
	e.expect("gh pr create --fill -b Mine --dry-run", "~body:\nMine\n", "", 0)
	e.expectWrites()

	e.repo.Branches["my_new-thing"] = strings.Repeat("e", 40)
	e.server.SetCompare(e.repo, "main", "my_new-thing",
		fakegithub.CompareCommit{SHA: "c1", Message: "One"}, fakegithub.CompareCommit{SHA: "c2", Message: "Two"})
	e.expect("gh pr create --fill -H my_new-thing", prURL+"\n", "", 0)
	if p := e.pull(1); p.Title != "my new thing" || p.Body != "- **One**\n- **Two**\n" {
		t.Errorf("filled %q %q", p.Title, p.Body)
	}
	e.repo.Branches["empty"] = strings.Repeat("f", 40)
	e.expect("gh pr create --fill -H empty", "",
		"could not compute title or body defaults: could not find any commits between main and empty\n", 1)
}

func TestPRCreateRetry(t *testing.T) {
	e := newWriteEnv(t)
	prepared := e.server.Now()
	e.withInvocation("inv-1", prepared, false)
	e.expect("gh pr create -t T -b 'Body\n' -l bug", prURL+"\n", "", 0)
	e.server.ResetRequests()

	// The retried attempt finds its own pull request and succeeds without
	// writing again.
	e.withInvocation("inv-1", prepared, true)
	e.expect("gh pr create -t T -b 'Body' -l bug", prURL+"\n", "", 0)
	e.expectWrites()
	// Metadata the first attempt did not apply is applied now.
	e.expect("gh pr create -t T -b Body -l bug,docs -a hubot", prURL+"\n", "", 0)
	e.expectWrites("PullRequestLabelsAdd", "PullRequestReplaceAssignees")
	if p := e.pull(1); !slices.Equal(p.Labels, []string{"bug", "docs"}) || !slices.Equal(p.Assignees, []string{"hubot"}) {
		t.Errorf("metadata %v %v", p.Labels, p.Assignees)
	}

	// A different title, or a pull request from before the invocation, is
	// not the earlier attempt's.
	e.expect("gh pr create -t Other -b Body", "", "~already exists:\n"+prURL+"\n", 1)
	e.withInvocation("inv-2", prepared.Add(time.Hour), true)
	e.expect("gh pr create -t T -b Body", "", "~already exists:\n"+prURL+"\n", 1)
	// Without the retry flag nothing is deduplicated.
	e.withInvocation("inv-1", prepared, false)
	e.expect("gh pr create -t T -b Body", "", "~already exists:\n"+prURL+"\n", 1)
	// Another author's pull request is never taken as our own.
	e.pull(1).Author = "hubot"
	e.withInvocation("inv-1", prepared, true)
	e.expect("gh pr create -t T -b Body", "", "~already exists:\n"+prURL+"\n", 1)
	e.expectWrites()
}

func TestPREdit(t *testing.T) {
	e := newWriteEnv(t)
	seedPull(e)
	e.server.ResetRequests()
	e.expect("gh pr edit 1 -t 'New title' -b 'New body' --add-label bug,docs --add-assignee @me,hubot "+
		"--add-reviewer hubot,octo/core -m v1", prURL+"\n", "", 0)
	p := e.pull(1)
	if p.Title != "New title" || p.Body != "New body" || !slices.Equal(p.Labels, []string{"bug", "docs"}) ||
		!slices.Equal(p.Assignees, []string{"monalisa", "hubot"}) || !slices.Equal(p.ReviewRequests, []string{"hubot", "octo/core"}) ||
		p.Milestone != "v1" {
		t.Errorf("edited %+v", p)
	}
	e.server.ResetRequests()
	// Repeating an edit changes nothing.
	e.expect("gh pr edit 1 -t 'New title' -b 'New body' --add-label bug -m v1 --add-assignee hubot", prURL+"\n", "", 0)
	e.expectWrites()

	e.repo.Branches["develop"] = strings.Repeat("c", 40)
	e.expect("gh pr edit --remove-label bug --remove-assignee @me --remove-reviewer octo/core --remove-milestone -B develop", prURL+"\n", "", 0)
	if p.Base != "develop" || !slices.Equal(p.Labels, []string{"docs"}) || !slices.Equal(p.Assignees, []string{"hubot"}) ||
		!slices.Equal(p.ReviewRequests, []string{"hubot"}) || p.Milestone != "" {
		t.Errorf("edited %+v", p)
	}
	e.expect("echo from stdin | gh pr edit feature -F -", prURL+"\n", "", 0)
	if p.Body != "from stdin\n" {
		t.Errorf("body %q", p.Body)
	}
	e.expect("gh pr edit https://github.com/octo/hello/pull/1 -t URL", prURL+"\n", "", 0)
	e.expect("gh pr edit -R octo/hello 1 -t Repo", prURL+"\n", "", 0)
	if p.Title != "Repo" {
		t.Errorf("title %q", p.Title)
	}
	e.server.ResetRequests()

	for _, c := range []struct{ script, stderr string }{
		{"gh pr edit 1", "~--title, --body, --reviewer, --assignee, --label, --project, or --milestone required when not running interactively\n\nUsage:"},
		{"gh pr edit 1 -m v1 --remove-milestone", "~specify only one of `--milestone` or `--remove-milestone`\n\nUsage:"},
		{"gh pr edit 1 -b x -F y", "~specify only one of `--body` or `--body-file`\n\nUsage:"},
		{"gh pr edit 1 --add-project Roadmap", "--add-project and --remove-project are not supported in AgentFS\n"},
		{"gh pr edit 1 --attach a.png", "--attach is not supported in AgentFS: uploading files is not available\n"},
		{"gh pr edit 1 --add-label nope", "'nope' not found\n"},
		{"gh pr edit 1 -m v9", "'v9' not found\n"},
		{"gh pr edit 9 -t x", "GraphQL: Could not resolve to a PullRequest with the number of 9. (repository.pullRequest)\n"},
		{"gh pr edit nobranch -t x", "no pull requests found for branch \"nobranch\"\n"},
		{"gh pr edit 1 2 -t x", "~accepts at most 1 arg(s), received 2"},
		{"gh pr edit 1 --web", "~unknown flag: --web"},
	} {
		e.expect(c.script, "", c.stderr, 1)
	}
	e.expectWrites()
}

func TestPRReady(t *testing.T) {
	e := newWriteEnv(t)
	seedPull(e)
	e.expect("gh pr ready 1", "", "! Pull request octo/hello#1 is already \"ready for review\"\n", 0)
	e.expect("gh pr ready --undo", "", "✓ Pull request octo/hello#1 is converted to \"draft\"\n", 0)
	if !e.pull(1).Draft {
		t.Error("not draft")
	}
	e.expect("gh pr ready 1 --undo", "", "! Pull request octo/hello#1 is already \"in draft\"\n", 0)
	e.expect("gh pr ready -R octo/hello 1", "", "✓ Pull request octo/hello#1 is marked as \"ready for review\"\n", 0)
	if e.pull(1).Draft {
		t.Error("still draft")
	}
	e.pull(1).State = "CLOSED"
	e.server.ResetRequests()
	e.expect("gh pr ready 1", "", "X Pull request octo/hello#1 is closed. Only draft pull requests can be marked as \"ready for review\"\n", 1)
	e.expect("gh pr ready -R octo/hello", "", "~argument required when using the --repo flag\n\nUsage:", 1)
	e.expectWrites()

	ro := newWriteEnv(t, func(c *Config) { c.ReadOnly = true })
	seedPull(ro)
	ro.expect("gh pr ready 1", "", "~not allowed", 1)
	ro.expectWrites()
}

func TestPRComment(t *testing.T) {
	e := newWriteEnv(t)
	seedPull(e)
	e.expect("gh pr comment 1 -b 'Looks good'", "~"+prURL+"#issuecomment-", "", 0)
	e.expect("printf 'From file' > /repo/c.md; gh pr comment -F c.md", "~"+prURL+"#issuecomment-", "", 0)
	e.expect("echo stdin | gh pr comment feature --body-file -", "~"+prURL+"#issuecomment-", "", 0)
	bodies := []string{}
	for _, c := range e.repo.Comments[1] {
		bodies = append(bodies, c.Body)
	}
	if !slices.Equal(bodies, []string{"Looks good", "From file", "stdin\n"}) {
		t.Errorf("comments %q", bodies)
	}
	e.server.ResetRequests()
	usage := "\n\nUsage:  gh pr comment"
	for _, c := range []struct{ script, stderr string }{
		{"gh pr comment 1", "~flags required when not running interactively" + usage},
		{"gh pr comment 1 -b a -F b", "~specify only one of `--body`, `--body-file`, `--editor`, or `--web`" + usage},
		{"gh pr comment 1 --create-if-none -b a", "~`--create-if-none` can only be used with `--edit-last`" + usage},
		{"gh pr comment 1 --yes -b a", "~`--yes` should only be used with `--delete-last`" + usage},
		{"gh pr comment 1 --delete-last -b a", "~should not provide comment body when using `--delete-last`" + usage},
		{"gh pr comment 1 --delete-last", "--delete-last is not supported in AgentFS: comments cannot be deleted\n"},
		{"gh pr comment 1 --edit-last -b a", "--edit-last is not supported in AgentFS: comments cannot be edited\n"},
		{"gh pr comment 1 --attach a.png", "--attach is not supported in AgentFS: uploading files is not available\n"},
		{"gh pr comment 1 --web", "--web is not supported in AgentFS because there is no browser; omit --web to print the result\n"},
		{"gh pr comment 1 -e", "~--editor is not supported in AgentFS"},
		{"gh pr comment -R octo/hello -b a", "~argument required when using the --repo flag" + usage},
		{"gh pr comment 1 -F nope.md", "open nope.md: no such file or directory\n"},
		{"gh pr comment -R evil/repo 1 -b a", "~evil/repo"},
	} {
		e.expect(c.script, "", c.stderr, 1)
	}
	e.expectWrites()
}

func TestPRCommentRetry(t *testing.T) {
	e := newWriteEnv(t)
	seedPull(e)
	prepared := e.server.Now()
	e.withInvocation("inv", prepared, false)
	first, _, _ := e.run("gh pr comment 1 -b hi")
	e.withInvocation("inv", prepared, true)
	e.expect("gh pr comment 1 -b hi", first, "", 0)
	if n := len(e.repo.Comments[1]); n != 1 {
		t.Errorf("comments = %d", n)
	}
}

func TestPRReview(t *testing.T) {
	e := newWriteEnv(t)
	p := e.server.AddPull(e.repo, "feature", "Add feature", "Body")
	p.Author = "hubot"
	e.server.ResetRequests()
	e.expect("gh pr review 1 --approve", "", "", 0)
	e.expect("gh pr review --comment -b interesting", "", "", 0)
	e.expect("gh pr review 1 -r -b 'needs more ASCII art'", "", "", 0)
	e.expect("printf 'from a file' > /repo/r.md; gh pr review 1 -a -F r.md", "", "", 0)
	e.expect("gh pr review -R octo/hello 1 -c -b remote", "", "", 0)
	var got []string
	for _, r := range e.repo.Reviews[1] {
		got = append(got, r.State+":"+r.Body)
	}
	want := []string{"APPROVED:", "COMMENTED:interesting", "CHANGES_REQUESTED:needs more ASCII art", "APPROVED:from a file", "COMMENTED:remote"}
	if !slices.Equal(got, want) {
		t.Errorf("reviews %q, want %q", got, want)
	}
	e.server.ResetRequests()

	usage := "\n\nUsage:  gh pr review"
	for _, c := range []struct{ script, stderr string }{
		{"gh pr review 1", "~--approve, --request-changes, or --comment required when not running interactively" + usage},
		{"gh pr review 1 -b x", "~--body unsupported without --approve, --request-changes, or --comment" + usage},
		{"gh pr review 1 -a -c -b x", "~need exactly one of --approve, --request-changes, or --comment" + usage},
		{"gh pr review 1 -c", "~body cannot be blank for comment review" + usage},
		{"gh pr review 1 -r", "~body cannot be blank for request-changes review" + usage},
		{"gh pr review 1 -a -b x -F y", "~specify only one of `--body` or `--body-file`" + usage},
		{"gh pr review -R octo/hello -a", "~argument required when using the --repo flag" + usage},
		{"gh pr review 1 -a --web", "~unknown flag: --web"},
	} {
		e.expect(c.script, "", c.stderr, 1)
	}
	e.expectWrites()

	// GitHub refuses approving one's own pull request.
	e.server.AddPull(e.repo, "mine", "Mine", "")
	e.expect("gh pr review 2 -a", "", "failed to create review: GraphQL: Review Can not approve your own pull request (addPullRequestReview)\n", 1)
}

func TestPRReviewRetry(t *testing.T) {
	e := newWriteEnv(t)
	e.server.AddPull(e.repo, "feature", "Add feature", "Body").Author = "hubot"
	prepared := e.server.Now()
	e.withInvocation("inv", prepared, false)
	e.expect("gh pr review 1 -c -b same; gh pr review 1 -c -b same", "", "", 0)
	e.server.ResetRequests()
	e.withInvocation("inv", prepared, true)
	// Both identical reviews of the script are found; nothing is written.
	e.expect("gh pr review 1 -c -b same; gh pr review 1 -c -b same", "", "", 0)
	e.expectWrites()
	// A third identical review in the retry is new.
	e.withInvocation("inv", prepared, true)
	e.expect("gh pr review 1 -c -b same; gh pr review 1 -c -b same; gh pr review 1 -c -b same", "", "", 0)
	e.expectWrites("PullRequestReviewAdd")
	if n := len(e.repo.Reviews[1]); n != 3 {
		t.Errorf("reviews = %d", n)
	}
}

func TestPRMergeGating(t *testing.T) {
	e := newWriteEnv(t)
	seedPull(e)
	for _, script := range []string{"gh pr merge 1 --squash", "gh pr close 1", "gh pr reopen 1"} {
		e.expect(script, "", "~is not allowed: the host has not enabled it for this session\n", 1)
	}
	e = newWriteEnv(t, enable("pr merge", "pr close"))
	seedPull(e)
	e.expect("gh pr merge 1 --squash --admin", "", "gh pr merge --admin is not allowed: the host has not enabled it for this session\n", 1)
	e.expect("gh pr merge 1 --squash -d", "", "gh pr merge --delete-branch is not allowed: the host has not enabled it for this session\n", 1)
	e.expect("gh pr close 1 -d", "", "gh pr close --delete-branch is not allowed: the host has not enabled it for this session\n", 1)
	e.expectWrites()
	if e.pull(1).State != "OPEN" {
		t.Error("state changed")
	}
	ro := newWriteEnv(t, enable("pr merge"), func(c *Config) { c.ReadOnly = true })
	seedPull(ro)
	ro.expect("gh pr merge 1 --squash", "", "~not allowed", 1)
	ro.expectWrites()
}

func TestPRMerge(t *testing.T) {
	e := newWriteEnv(t, enable("pr merge", "pr merge --admin", "pr merge --delete-branch"))
	seedPull(e)
	e.server.ResetRequests()
	usage := "\n\nUsage:  gh pr merge"
	for _, c := range []struct{ script, stderr string }{
		{"gh pr merge 1", "~--merge, --rebase, or --squash required when not running interactively" + usage},
		{"gh pr merge 1 --merge --squash", "~only one of --merge, --rebase, or --squash can be enabled" + usage},
		{"gh pr merge 1 --auto --admin", "~specify only one of `--auto`, `--disable-auto`, or `--admin`" + usage},
		{"gh pr merge 1 -s -b x -F y", "~specify only one of `--body` or `--body-file`" + usage},
		{"gh pr merge 1 --auto -s", "--auto and --disable-auto are not supported in AgentFS: auto-merge is not available\n"},
		{"gh pr merge 1 --disable-auto", "--auto and --disable-auto are not supported in AgentFS: auto-merge is not available\n"},
		{"gh pr merge 1 -s -A me@example.com", "--author-email is not supported in AgentFS\n"},
		{"gh pr merge -R octo/hello -s", "~argument required when using the --repo flag" + usage},
		{"gh pr merge 1 -s --match-head-commit 123", "GraphQL: Head branch was modified. Review and try the merge again. (mergePullRequest)\n"},
	} {
		e.expect(c.script, "", c.stderr, 1)
	}
	e.expectWrites("PullRequestMerge") // the conditional merge GitHub refused

	e.pull(1).MergeStateStatus = "BLOCKED"
	e.expect("gh pr merge 1 -s", "", "X Pull request octo/hello#1 is not mergeable: the base branch policy prohibits the merge.\n"+
		"To have the pull request merged after all the requirements have been met, add the `--auto` flag.\n"+
		"To use administrator privileges to immediately merge the pull request, add the `--admin` flag.\n", 1)
	e.pull(1).MergeStateStatus = "BEHIND"
	e.expect("gh pr merge 1 -s", "", "X Pull request octo/hello#1 is not mergeable: the head branch is not up to date with the base branch.\n"+
		"To have the pull request merged after all the requirements have been met, add the `--auto` flag.\n"+
		"To use administrator privileges to immediately merge the pull request, add the `--admin` flag.\n", 1)
	e.pull(1).MergeStateStatus = "DIRTY"
	e.expect("gh pr merge 1 -s --admin", "", "X Pull request octo/hello#1 is not mergeable: the merge commit cannot be cleanly created.\n"+
		"To have the pull request merged after all the requirements have been met, add the `--auto` flag.\n", 1)
	e.expectWrites()

	e.pull(1).MergeStateStatus = "BEHIND"
	e.pull(1).Mergeable = "MERGEABLE"
	e.expect("gh pr merge 1 --squash --admin -t 'Subject' -b 'Body'", "", "", 0)
	if p := e.pull(1); p.State != "MERGED" {
		t.Errorf("state %s", p.State)
	}
	e.expectWrites("PullRequestMerge")
	e.expect("gh pr merge 1 --squash", "", "! Pull request octo/hello#1 was already merged\n", 0)
	e.expectWrites()
}

func TestPRMergeDeleteBranch(t *testing.T) {
	e := newWriteEnv(t, enable("pr merge", "pr merge --delete-branch"))
	seedPull(e)
	e.server.ResetRequests()
	// The current mount is on the head branch: it switches to the base.
	e.expectSwitching("gh pr merge --merge -d", "", "", 0)
	if m := e.state.Mounts["/repo"]; m.Branch != "main" || m.Commit != e.repo.Branches["main"] {
		t.Errorf("mount %+v", m)
	}
	if _, ok := e.repo.Branches["feature"]; ok {
		t.Error("remote branch not deleted")
	}
	e.expectWrites("PullRequestMerge", "DELETE /repos/octo/hello/git/refs/heads/feature")
	// Deleting after the merge already happened only touches the mount.
	e.expectSwitching("gh pr merge 1 --merge -d", "", "! Pull request octo/hello#1 was already merged\n", 0)
	e.expectWrites()

	// Unpushed commits keep the mount where it is, as git checkout does.
	e.repo.Branches["two"] = strings.Repeat("2", 40)
	e.server.AddPull(e.repo, "two", "Two", "")
	e.setBranch("/repo", "two")
	e.state.Pending["/repo"] = []vfs.LocalCommit{{ID: "1", Message: "wip"}}
	e.server.ResetRequests()
	e.expectSwitching("gh pr merge 2 --rebase -d", "", "checkout requires an empty index and no unpublished commits\n", 1)
	e.expectWrites("PullRequestMerge")
}

func TestPRMergeRetry(t *testing.T) {
	e := newWriteEnv(t, enable("pr merge", "pr merge --delete-branch"))
	seedPull(e)
	e.setBranch("/repo", "main")
	prepared := e.server.Now()
	e.withInvocation("inv", prepared, false)
	e.expect("gh pr merge 1 -s", "", "", 0)
	e.server.ResetRequests()
	// The retried attempt sees its own merge: no warning, and the remote
	// branch is still deleted.
	e.withInvocation("inv", prepared, true)
	e.expect("gh pr merge 1 -s -d", "", "", 0)
	e.expectWrites("DELETE /repos/octo/hello/git/refs/heads/feature")
	// A branch already deleted by the earlier attempt is fine.
	e.expect("gh pr merge 1 -s -d", "", "", 0)
	e.expectWrites("DELETE /repos/octo/hello/git/refs/heads/feature")
}

func TestPRCloseReopen(t *testing.T) {
	e := newWriteEnv(t, enable("pr close", "pr reopen", "pr close --delete-branch"))
	seedPull(e)
	e.server.ResetRequests()
	e.expect("gh pr close 1 -c 'Not needed'", "", "✓ Closed pull request octo/hello#1 (Add feature)\n", 0)
	if p := e.pull(1); p.State != "CLOSED" || len(e.repo.Comments[1]) != 1 || e.repo.Comments[1][0].Body != "Not needed" {
		t.Errorf("closed %+v %v", p, e.repo.Comments[1])
	}
	e.expect("gh pr close feature", "", "! Pull request octo/hello#1 (Add feature) is already closed\n", 0)
	e.expect("gh pr reopen 1 -c back", "", "✓ Reopened pull request octo/hello#1 (Add feature)\n", 0)
	e.expect("gh pr reopen 1", "", "! Pull request octo/hello#1 (Add feature) is already open\n", 0)
	e.expectWrites("POST /repos/octo/hello/issues/1/comments", "PullRequestClose", "POST /repos/octo/hello/issues/1/comments", "PullRequestReopen")

	usage := "\n\nUsage:  gh pr close"
	e.expect("gh pr close", "", "~cannot close pull request: number, url, or branch required"+usage, 1)
	e.expect("gh pr close 1 2", "", "~too many arguments"+usage, 1)
	e.expect("gh pr reopen", "", "~accepts 1 arg(s), received 0", 1)
	e.expect("gh pr close 9", "", "GraphQL: Could not resolve to a PullRequest with the number of 9. (repository.pullRequest)\n", 1)
	e.expectWrites()

	// With --delete-branch from the head branch's mount, the mount moves to
	// the default branch and the remote branch is deleted.
	e.expectSwitching("gh pr close 1 -d", "",
		"✓ Closed pull request octo/hello#1 (Add feature)\n✓ Deleted branch feature and switched to branch main\n", 0)
	if e.state.Mounts["/repo"].Branch != "main" {
		t.Errorf("mount %+v", e.state.Mounts["/repo"])
	}
	e.expectWrites("PullRequestClose", "DELETE /repos/octo/hello/git/refs/heads/feature")

	// Outside a mount of the repository the local branch is skipped.
	e.repo.Branches["two"] = strings.Repeat("2", 40)
	e.server.AddPull(e.repo, "two", "Two", "")
	e.server.ResetRequests()
	e.expect("cd /plain && gh pr close -R octo/hello 2 -d", "", "✓ Closed pull request octo/hello#2 (Two)\n✓ Deleted branch two\n", 0)
	e.repo.Branches["three"] = strings.Repeat("3", 40)
	e.server.AddPull(e.repo, "three", "Three", "")
	e.expect("cd /plain && gh pr close https://github.com/octo/hello/pull/3 -d", "",
		"✓ Closed pull request octo/hello#3 (Three)\n! Skipped deleting the local branch since current directory is not a git repository\n✓ Deleted branch three\n", 0)
	e.server.ResetRequests()
	e.expect("gh pr close 3 -d", "", "! Pull request octo/hello#3 (Three) is already closed\n", 0)
	e.expectWrites()

	// Forks keep their branch.
	e.server.AddCrossRepoPull(e.repo, "hubot", "patch", "From fork", "")
	e.expect("gh pr close 4 -d", "", "✓ Closed pull request octo/hello#4 (From fork)\n"+
		"! Skipped deleting the remote branch of a pull request from fork\n✓ Deleted branch patch\n", 0)
	e.expectWrites("PullRequestClose")

	// Merged pull requests can be neither closed nor reopened.
	e.pull(2).State = "MERGED"
	e.expect("gh pr close 2", "", "X Pull request octo/hello#2 (Two) can't be closed because it was already merged\n", 1)
	e.expect("gh pr reopen 2", "", "X Pull request octo/hello#2 (Two) can't be reopened because it was already merged\n", 1)
	e.expectWrites()
}

func TestPRCloseCommentRetry(t *testing.T) {
	e := newWriteEnv(t, enable("pr close"))
	seedPull(e)
	prepared := e.server.Now()
	e.withInvocation("inv", prepared, false)
	e.expect("gh pr close 1 -c bye", "", "~✓ Closed", 0)
	// The earlier attempt commented and closed; the retry reports the state.
	e.withInvocation("inv", prepared, true)
	e.pull(1).State = "OPEN" // as if the close itself was lost
	e.expect("gh pr close 1 -c bye", "", "~✓ Closed", 0)
	if n := len(e.repo.Comments[1]); n != 1 {
		t.Errorf("comments = %d", n)
	}
}

func TestPRCheckout(t *testing.T) {
	e := newWriteEnv(t)
	seedPull(e)
	e.setBranch("/repo", "main")
	e.server.ResetRequests()
	e.expectSwitching("gh pr checkout 1", "Your branch is up to date with 'origin/feature'.\n", "Switched to branch 'feature'\n", 0)
	if m := e.state.Mounts["/repo"]; m.Branch != "feature" || m.Commit != strings.Repeat("b", 40) {
		t.Errorf("mount %+v", m)
	}
	// Already on the branch: gh fast-forwards it (git merge --ff-only).
	e.expectSwitching("gh pr co https://github.com/octo/hello/pull/1", "Already up to date.\n", "", 0)
	e.setBranch("/repo", "main")
	e.expectSwitching("gh pr checkout feature", "Your branch is up to date with 'origin/feature'.\n", "Switched to branch 'feature'\n", 0)
	e.setBranch("/repo", "main")
	e.expectSwitching("gh pr checkout -R octo/hello 1", "Your branch is up to date with 'origin/feature'.\n", "Switched to branch 'feature'\n", 0)
	e.expectWrites()

	e.setBranch("/repo", "main")
	e.state.Pending["/repo"] = []vfs.LocalCommit{{ID: "1", Message: "wip"}}
	e.expectSwitching("gh pr checkout 1", "", "checkout requires an empty index and no unpublished commits\n", 1)
	delete(e.state.Pending, "/repo")

	usage := "\n\nUsage:  gh pr checkout"
	for _, c := range []struct{ script, stderr string }{
		{"gh pr checkout", "~pull request number, URL, or branch required when not running interactively" + usage},
		{"gh pr checkout --worktree ''", "~--worktree cannot be blank" + usage},
		{"gh pr checkout 1 2", "~accepts at most 1 arg(s), received 2"},
		{"gh pr checkout 1 -b local", "--branch is not supported in AgentFS: gh pr checkout switches the current mount to the pull request's head branch\n"},
		{"gh pr checkout 1 --detach", "~--detach is not supported in AgentFS"},
		{"gh pr checkout 1 -f", "~--force is not supported in AgentFS"},
		{"gh pr checkout 1 --recurse-submodules", "~--recurse-submodules is not supported in AgentFS"},
		{"gh pr checkout 1 --worktree /tmp/x", "~--worktree is not supported in AgentFS"},
		{"cd /plain && gh pr checkout -R octo/hello 1", "gh pr checkout switches the current directory's mount, which is not octo/hello; cd into its mount first\n"},
		{"gh pr checkout 9", "GraphQL: Could not resolve to a PullRequest with the number of 9. (repository.pullRequest)\n"},
	} {
		e.expectSwitching(c.script, "", c.stderr, 1)
	}
	e.server.AddCrossRepoPull(e.repo, "hubot", "patch", "From fork", "")
	e.expectSwitching("gh pr checkout 2", "", "pull request octo/hello#2 comes from the fork hubot/hello; checking out pull requests from forks is not supported in AgentFS\n", 1)
	if e.state.Mounts["/repo"].Branch != "main" {
		t.Errorf("mount moved: %+v", e.state.Mounts["/repo"])
	}
}

func TestPRFindByBranch(t *testing.T) {
	e := newWriteEnv(t)
	old := e.server.AddPull(e.repo, "feature", "Old", "")
	old.State = "CLOSED"
	e.server.AddPull(e.repo, "feature", "Current", "")
	// The open pull request wins over a newer closed one.
	e.expect("gh pr edit feature -t Renamed", "https://github.com/octo/hello/pull/2\n", "", 0)
	if old.Title != "Old" || e.pull(2).Title != "Renamed" {
		t.Errorf("edited the wrong pull request")
	}
	// As in gh, OWNER:BRANCH only matches heads in forks.
	e.expect("gh pr edit octo:feature -t Again", "", "no pull requests found for branch \"octo:feature\"\n", 1)
	e.expect("gh pr edit hubot:feature -t x", "", "no pull requests found for branch \"hubot:feature\"\n", 1)
	// A closed pull request from the default branch is ignored.
	e.repo.Branches["main"] = strings.Repeat("a", 40)
	pm := e.server.AddPull(e.repo, "main", "From main", "")
	pm.State = "CLOSED"
	e.expect("gh pr edit main -t x", "", "no pull requests found for branch \"main\"\n", 1)
}
