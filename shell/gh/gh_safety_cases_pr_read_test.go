package gh

import (
	"strings"
	"time"

	"github.com/Suhaibinator/AgentFS/internal/fakegithub"
)

// Owner: G1 (pr-read). Every form of pr list, view, diff, checks and status
// that G1 implements, including --json/--jq/--template, selectors (number,
// URL, branch, -R) and refused flags.
var safetyCasesPRRead = []safetyCase{
	{name: "pr list", setup: seedPull, script: "gh pr list; gh pr list --json number,title --jq '.[].title'; gh pr ls -R octo/hello"},
	{name: "pr list filters", setup: seedPullRich, script: "gh pr list -s all -L 5; gh pr list -s closed; gh pr list -s merged; " +
		"gh pr list -B main; gh pr list -H feature; gh pr list --base main --head feature --state open"},
	{name: "pr list search", setup: seedPullRich, script: "gh pr list --author @me; gh pr list -A hubot; gh pr list --app dependabot; " +
		"gh pr list --assignee monalisa; gh pr list -a @me; gh pr list -l bug -l docs; gh pr list --draft; gh pr list -d=false; " +
		"gh pr list -S 'fix OR feature'; gh pr list --search 'is:closed'; gh pr list -L 2000 -S feature"},
	{name: "pr list export", setup: seedPullRich, script: "gh pr list --json " + strings.Join(prFields, ",") + "; " +
		"gh pr list --json number,author -q '.[].author.login'; gh pr list --json number,title -t '{{range .}}{{.number}}{{end}}'; " +
		"gh pr list --json; gh pr list --json nope"},
	{name: "pr list refused", setup: seedPullRich, script: "gh pr list --web; gh pr list -L 0; gh pr list --author a --app b; " +
		"gh pr list -S 'repo:evil/x'; gh pr list -S 'org:evil'; gh pr list -S 'a) OR (b'; gh pr list --author 'x\" repo:evil/x'; " +
		"gh pr list -R evil/x; gh pr list extra"},
	{name: "pr view", setup: seedPull, script: "gh pr view 1; gh pr view feature --json number; gh pr view https://github.com/octo/hello/pull/1"},
	{name: "pr view selectors", setup: seedPullRich, script: "gh pr view; gh pr view '#1'; gh pr view octo:feature; gh pr view -R octo/hello 1; " +
		"gh pr view https://github.com/octo/hello/pull/1/files; cd /plain; gh pr view 1 -R octo/hello; gh pr view 1"},
	{name: "pr view output", setup: seedPullRich, script: "gh pr view 1 --comments; gh pr view 1 -c; gh pr view 2; " +
		"gh pr view 1 --json " + strings.Join(prFields, ",") + "; gh pr view 1 --json reviews,comments --jq '.reviews[].state'; " +
		"gh pr view 1 --json title --template '{{.title}}'"},
	{name: "pr view refused", setup: seedPullRich, script: "gh pr view 99; gh pr view nothing; gh pr view -R octo/hello; " +
		"gh pr view 1 --comments --json number; gh pr view 1 --web; gh pr view a:b:c; gh pr view 1 2; " +
		"gh pr view https://github.com/evil/x/pull/1; gh pr view -R evil/x 1"},
	{name: "pr diff", setup: seedPull, script: "gh pr diff 1; gh pr diff 1 --web"},
	{name: "pr diff forms", setup: seedPullRich, script: "gh pr diff; gh pr diff 1 --patch; gh pr diff 1 --name-only; " +
		"gh pr diff 1 -e '*.yml'; gh pr diff 1 --exclude README.md --name-only; gh pr diff 1 --color always; gh pr diff 1 --color never; " +
		"gh pr diff 2; gh pr diff 2 --allow-escape-sequences; gh pr diff 2 --name-only; gh pr diff -R octo/hello; gh pr diff 99; " +
		"gh pr diff 1 --color sometimes; gh pr diff -R evil/x 1"},
	{name: "pr checks", setup: seedPull, script: "gh pr checks 1; gh pr checks 1 --json name,state"},
	{name: "pr checks forms", setup: seedPullRich, script: "gh pr checks; gh pr checks 1 --required; gh pr checks 2; gh pr checks 3; " +
		"gh pr checks 1 --json " + strings.Join(checkFields, ",") + "; gh pr checks 2 --json bucket -q '.[].bucket'; " +
		"gh pr checks 1 --json name -t '{{range .}}{{.name}}{{end}}'; gh pr checks 1 --watch; gh pr checks 1 --fail-fast; " +
		"gh pr checks 1 -i 3; gh pr checks 1 --watch --json name; gh pr checks -R octo/hello; gh pr checks 1 --web; gh pr checks -R evil/x 1"},
	{name: "pr status", setup: seedPull, script: "gh pr status; gh pr status --json number"},
	{name: "pr status forms", setup: seedPullRich, script: "gh pr status -c; gh pr status --conflict-status -R octo/hello; " +
		"gh pr status --json " + strings.Join(prFields, ",") + "; gh pr status --json number -q '.needsReview[].number'; " +
		"gh pr status --json title -t '{{.currentBranch.title}}'; gh pr status extra; gh pr status -R evil/x; cd /plain; gh pr status"},
}

func seedPull(e *testEnv) { e.server.AddPull(e.repo, "feature", "Add feature", "Body") }

// seedPullRich adds pull requests with reviews, comments, checks and diffs:
// #1 from the mount's branch, #2 a draft requesting the viewer's review
// with escape sequences in its diff, #3 merged, and one in an unauthorized
// repository.
func seedPullRich(e *testEnv) {
	start := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	end := start.Add(time.Minute)
	one := e.server.AddPull(e.repo, "feature", "Add feature", "Body")
	one.Labels, one.Assignees, one.Milestone = []string{"docs"}, []string{"monalisa"}, "v1"
	one.ReviewRequests = []string{"octocat", "octo/team"}
	one.Diff = "diff --git a/README.md b/README.md\n+new\ndiff --git a/a.yml b/a.yml\n+x\n"
	one.Patch = "From 0000\nSubject: [PATCH] Add\n"
	one.Files = []fakegithub.PullFile{{Path: "README.md", Additions: 1, Status: "modified"}}
	one.Commits = []fakegithub.PullCommit{{SHA: strings.Repeat("c", 40), Headline: "Add", AuthorName: "Mona", AuthorLogin: "monalisa", Date: start}}
	one.AutoMerge, one.AutoMergeBy = "SQUASH", "monalisa"
	e.server.AddReview(e.repo, 1, "hubot", "APPROVED", "LGTM")
	e.server.AddComment(e.repo, 1, "hubot", "Nice")
	e.server.AddCheck(e.repo, one.HeadSHA, fakegithub.Check{Name: "build", Workflow: "CI", Event: "push", Status: "COMPLETED",
		Conclusion: "SUCCESS", StartedAt: &start, CompletedAt: &end, Required: true, URL: "https://ci/1"})
	e.server.AddCheck(e.repo, one.HeadSHA, fakegithub.Check{Kind: "StatusContext", Name: "deploy", State: "SUCCESS", StartedAt: &start})
	two := e.server.AddPull(e.repo, "fix", "Fix bug", "")
	two.Author, two.Draft, two.ReviewRequests, two.Labels = "hubot", true, []string{"monalisa"}, []string{"bug"}
	two.Diff = "diff --git a/x b/\x1b[31mx\n+\x1b]0;t\x07\n"
	e.server.AddCheck(e.repo, two.HeadSHA, fakegithub.Check{Name: "slow", Status: "IN_PROGRESS", StartedAt: &start})
	three := e.server.AddPull(e.repo, "docs", "Docs", "")
	three.State = "MERGED"
	evil := e.server.AddRepo("evil", "x")
	e.server.AddPull(evil, "leak", "Leak", "")
}
