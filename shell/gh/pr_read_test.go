package gh

// Owner: G1 (pr-read). gh pr list, view, diff, checks and status against the
// fake's model: output, errors, exit statuses, JSON export and safety.

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/internal/fakegithub"
	"github.com/Suhaibinator/AgentFS/scm"
)

// seedPulls adds three pull requests to octo/hello: #1 by the viewer from
// "feature" (the mount's branch), #2 a draft by hubot requesting the
// viewer's review, and #3 a merged one.
func seedPulls(e *testEnv) (*fakegithub.Pull, *fakegithub.Pull, *fakegithub.Pull) {
	one := e.server.AddPull(e.repo, "feature", "Add   feature\nnow", "Feature body")
	one.Labels = []string{"enhancement", "Bug"}
	one.Assignees = []string{"monalisa"}
	one.Additions, one.Deletions = 12, 3
	one.Milestone = "v1"
	one.Diff = "diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -1 +1 @@\n-old\n+new\n" +
		"diff --git a/gen/out.yml b/gen/out.yml\n--- a/gen/out.yml\n+++ b/gen/out.yml\n@@ -1 +1 @@\n-a\n+b\n"
	one.Patch = "From 0000 Mon Sep 17 00:00:00 2001\nSubject: [PATCH] Add feature\n"
	two := e.server.AddPull(e.repo, "fix", "Fix bug", "")
	two.Author, two.Draft = "hubot", true
	two.ReviewRequests = []string{"monalisa"}
	two.ReviewDecision = "REVIEW_REQUIRED"
	two.Labels = []string{"bug"}
	three := e.server.AddPull(e.repo, "docs", "Improve docs", "")
	three.State = "MERGED"
	return one, two, three
}

func TestPRList(t *testing.T) {
	e := newTestEnv(t)
	seedPulls(e)
	e.expect("gh pr list", "2\tFix bug\tfix\tDRAFT\t2026-01-02T03:04:07Z\n1\tAdd feature now\tfeature\tOPEN\t2026-01-02T03:04:06Z\n", "", 0)
	e.expect("gh pr ls -s merged", "3\tImprove docs\tdocs\tMERGED\t2026-01-02T03:04:08Z\n", "", 0)
	e.expect("gh pr list -s all -L 1", "3\tImprove docs\tdocs\tMERGED\t2026-01-02T03:04:08Z\n", "", 0)
	e.expect("gh pr list -H fix", "~2\tFix bug", "", 0)
	e.expect("gh pr list --author hubot", "2\tFix bug\tfix\tDRAFT\t2026-01-02T03:04:07Z\n", "", 0)
	e.expect("gh pr list --author @me", "1\tAdd feature now\tfeature\tOPEN\t2026-01-02T03:04:06Z\n", "", 0)
	e.expect("gh pr list --label bug", "~2\tFix bug", "", 0)
	e.expect("gh pr list --draft=false", "~1\tAdd feature now", "", 0)
	e.expect("gh pr list --assignee monalisa", "~1\tAdd feature now", "", 0)
	e.expect("gh pr list --search 'is:merged docs'", "~3\tImprove docs", "", 0)

	// No results: silent and successful when stdout is not a terminal.
	e.expect("gh pr list --author nobody", "", "", 0)
	e.expect("gh pr list -B nothing", "", "", 0)

	// JSON, jq and templates on the list's fields.
	e.expect("gh pr list --json number,title,isDraft,headRefName",
		`[{"headRefName":"fix","isDraft":true,"number":2,"title":"Fix bug"},{"headRefName":"feature","isDraft":false,"number":1,"title":"Add   feature\nnow"}]`+"\n", "", 0)
	e.expect("gh pr list --json number,author --jq '.[] | \"\\(.number) \\(.author.login)\"'", "2 hubot\n1 monalisa\n", "", 0)
	e.expect(`gh pr list --json number,labels --template '{{range .}}#{{.number}}:{{range .labels}} {{.name}}{{end}}{{"\n"}}{{end}}'`,
		"#2: bug\n#1: enhancement Bug\n", "", 0)
	e.expect("gh pr list --json number --jq length -s all", "3\n", "", 0)
	e.expect("gh pr list --json headRepositoryOwner,isCrossRepository --jq '.[0]'",
		`{"headRepositoryOwner":{"id":"U_1002","login":"octo"},"isCrossRepository":false}`+"\n", "", 0)
}

func TestPRListErrors(t *testing.T) {
	e := newTestEnv(t)
	e.expect("gh pr list --limit 0", "", "~invalid value for --limit: 0\n\nUsage:  gh pr list [flags]", 1)
	e.expect("gh pr list --author a --app b", "", "~specify only `--author` or `--app`\n", 1)
	e.expect("gh pr list -s bogus", "", "~invalid argument \"bogus\" for \"-s, --state\" flag", 1)
	e.expect("gh pr list extra", "", "~unknown argument \"extra\"", 1)
	e.expect("gh pr list --web", "", "--web is not supported in AgentFS because there is no browser; omit --web to print the result\n", 1)
	e.expect("gh pr list --json nope", "", "~Unknown JSON field: \"nope\"", 1)
	if n := len(e.server.Requests()); n != 0 {
		t.Errorf("refused commands sent %d requests", n)
	}
}

func TestPRListSearchStaysInRepository(t *testing.T) {
	e := newTestEnv(t)
	seedPulls(e)
	other := e.server.AddRepo("evil", "x")
	leak := e.server.AddPull(other, "leak", "Secret leak", "")
	leak.Author = "monalisa"
	for _, script := range []string{
		"gh pr list --search 'repo:evil/x'",
		"gh pr list --search 'leak org:evil'",
		"gh pr list --search 'user:evil'",
		"gh pr list --search 'owner:evil'",
		"gh pr list --search 'a) OR (repo:evil/x'",
		"gh pr list --search 'a) OR (b'",
		"gh pr list --search '(a'",
		`gh pr list --author 'x repo:evil/x'`,
		`gh pr list --author 'x" OR repo:evil/x "'`,
		`gh pr list --label 'a" repo:evil/x "b'`,
		`gh pr list --assignee 'org:evil'`,
		`gh pr list -B 'x\'`,
	} {
		stdout, stderr, code := e.run(script)
		if code != 1 || stdout != "" || stderr == "" {
			t.Errorf("%s: status %d, stdout %q, stderr %q; want a refusal", script, code, stdout, stderr)
		}
	}
	if queries := e.server.SearchQueries(); len(queries) != 0 {
		t.Errorf("refused searches reached GitHub: %q", queries)
	}
	// Boolean operators are grouped so the repository scope still applies.
	e.expect("gh pr list --search 'leak OR feature' --json number,title", `[{"number":1,"title":"Add   feature\nnow"}]`+"\n", "", 0)
	queries := e.server.SearchQueries()
	if len(queries) != 1 || queries[0] != "( leak OR feature ) repo:octo/hello state:open type:pr" {
		t.Errorf("queries = %q", queries)
	}
	e.expect("gh pr list --author @me --json number --jq '.[].number'", "1\n", "", 0)
}

func TestPRView(t *testing.T) {
	e := newTestEnv(t)
	one, _, _ := seedPulls(e)
	e.server.AddReview(e.repo, 1, "hubot", "APPROVED", "LGTM")
	e.server.AddReview(e.repo, 1, "octocat", "PENDING", "")
	e.server.AddComment(e.repo, 1, "hubot", "First!")
	one.ReviewRequests = []string{"octo/reviewers", "octocat"}
	one.AutoMerge, one.AutoMergeBy = "SQUASH", "monalisa"
	want := "title:\tAdd   feature\nnow\nstate:\tOPEN\nauthor:\tmonalisa (Mona Lisa Octocat)\nlabels:\tBug, enhancement\n" +
		"assignees:\tmonalisa (Mona Lisa Octocat)\nreviewers:\thubot (Approved), octo/reviewers (Requested), octocat (Requested)\n" +
		"projects:\t\nmilestone:\tv1\nnumber:\t1\nurl:\thttps://github.com/octo/hello/pull/1\nadditions:\t12\ndeletions:\t3\n" +
		"auto-merge:\tenabled\tmonalisa\tsquash\n--\nFeature body\n"
	e.expect("gh pr view 1", want, "", 0)
	e.expect("gh pr view", want, "", 0) // the mount's branch
	e.expect("gh pr view feature", want, "", 0)
	// As in gh, OWNER:BRANCH matches only a fork's head label.
	e.expect("gh pr view octo:feature", "", "no pull requests found for branch \"octo:feature\"\n", 1)
	e.expect("gh pr view '#1'", want, "", 0)
	e.expect("gh pr view https://github.com/octo/hello/pull/1", want, "", 0)
	e.expect("gh pr view https://github.com/octo/hello/pull/1/files", want, "", 0)
	e.expect("gh pr view 1 -R octo/hello", want, "", 0)
	e.expect("cd /plain; gh pr view 1 -R octo/hello", want, "", 0)

	e.expect("gh pr view 1 --comments",
		"author:\thubot\nassociation:\tnone\nedited:\tfalse\nstatus:\tapproved\n--\nLGTM\n--\n"+
			"author:\thubot\nassociation:\tnone\nedited:\tfalse\nstatus:\tnone\n--\nFirst!\n--\n", "", 0)

	e.expect("gh pr view 1 --json number,title,state,isDraft,reviewDecision,baseRefName,headRefName",
		`{"baseRefName":"main","headRefName":"feature","isDraft":false,"number":1,"reviewDecision":"","state":"OPEN","title":"Add   feature\nnow"}`+"\n", "", 0)
	e.expect("gh pr view 1 --json reviewRequests --jq '.reviewRequests'",
		`[{"__typename":"Team","name":"reviewers","slug":"octo/reviewers"},{"__typename":"User","login":"octocat"}]`+"\n", "", 0)
	e.expect("gh pr view 1 --json reviews --jq '.reviews[] | [.author.login, .state] | @tsv'", "hubot\tAPPROVED\noctocat\tPENDING\n", "", 0)
	e.expect("gh pr view 1 --json latestReviews --jq '.latestReviews | length'", "1\n", "", 0)
	e.expect("gh pr view 1 --json comments --jq '.comments[0].body'", "First!\n", "", 0)
	e.expect("gh pr view 1 --json autoMergeRequest --jq .autoMergeRequest.mergeMethod", "SQUASH\n", "", 0)
	e.expect("gh pr view 2 --json author,isDraft --template '{{.author.login}} {{.isDraft}}'", "hubot true", "", 0)
	e.expect("gh pr view 1 --json milestone,labels --jq '[.milestone.title, (.labels | map(.name) | join(\",\"))] | @tsv'", "v1\tenhancement,Bug\n", "", 0)
}

func TestPRViewErrors(t *testing.T) {
	e := newTestEnv(t)
	seedPulls(e)
	e.server.AddRepo("evil", "x")
	e.expect("gh pr view 99", "", "GraphQL: Could not resolve to a PullRequest with the number of 99. (repository.pullRequest)\n", 1)
	e.expect("gh pr view nothing", "", "no pull requests found for branch \"nothing\"\n", 1)
	e.expect("gh pr view -R octo/hello", "", "~argument required when using the --repo flag\n\nUsage:", 1)
	e.expect("gh pr view 1 --comments --json number", "", "~specify only one of --comments or --json\n", 1)
	e.expect("gh pr view 1 2", "", "~accepts at most 1 arg(s), received 2", 1)
	e.expect("gh pr view 1 --web", "", "~--web is not supported in AgentFS", 1)
	e.expect("gh pr view a:b:c", "", "invalid qualified head ref format 'a:b:c'\n", 1)
	e.expect("gh pr view https://github.com/evil/x/pull/1", "", "~github.com/evil/x is not authorized", 1)
	e.expect("gh pr view 1 -R evil/x", "", "~github.com/evil/x is not authorized", 1)
	e.expect("gh pr view https://github.com/octo/hello/issues/1", "", "~", 1)
	e.expect("cd /plain; gh pr view 1", "", "~", 1)
	for _, r := range e.server.Requests() {
		if strings.Contains(r.Path, "evil") || r.Variables["owner"] == "evil" {
			t.Errorf("unauthorized request %s %s %v", r.Method, r.Path, r.Variables)
		}
	}
}

func TestPRViewAuthorizedRepository(t *testing.T) {
	e := newTestEnv(t, func(c *Config) {
		c.Authorize = func(_ context.Context, host, repo string) bool { return host == "github.com" && repo == "acme/public" }
	})
	public := e.server.AddRepo("acme", "public")
	e.server.AddPull(public, "x", "Public change", "")
	e.server.AddRepo("acme", "private")
	e.expect("gh pr view 1 -R acme/public --json title --jq .title", "Public change\n", "", 0)
	e.expect("gh pr list -R acme/public --json number --jq '.[].number'", "1\n", "", 0)
	e.expect("gh pr view 1 -R acme/private", "", "~not authorized", 1)
	e.expect("gh pr list -R acme/private", "", "~not authorized", 1)
	e.expect("gh pr status -R acme/private", "", "~not authorized", 1)
	e.expect("gh pr checks 1 -R acme/private", "", "~not authorized", 1)
	e.expect("gh pr diff 1 -R acme/private", "", "~not authorized", 1)
}

func TestPRViewJSONFields(t *testing.T) {
	if missing := MissingJSONFields(&scm.PullRequest{}, prFields); len(missing) > 0 {
		t.Errorf("pull request JSON lacks %q", missing)
	}
	if missing := MissingJSONFields(prCheck{}, checkFields); len(missing) > 0 {
		t.Errorf("check JSON lacks %q", missing)
	}
	if !slices.IsSorted(prFields) || !slices.IsSorted(checkFields) {
		t.Error("field lists are not sorted")
	}

	e := newTestEnv(t)
	one, _, _ := seedPulls(e)
	one.Files = []fakegithub.PullFile{{Path: "README.md", Additions: 1, Deletions: 1, Status: "modified"}}
	one.Commits = []fakegithub.PullCommit{{SHA: strings.Repeat("c", 40), Headline: "Add", AuthorName: "Mona", AuthorEmail: "mona@example.com", AuthorLogin: "monalisa", Date: e.server.Now()}}
	e.server.AddCheck(e.repo, one.HeadSHA, fakegithub.Check{Name: "build", Status: "COMPLETED", Conclusion: "SUCCESS"})
	e.server.AddCheck(e.repo, one.HeadSHA, fakegithub.Check{Kind: "StatusContext", Name: "ci/legacy", State: "PENDING"})
	stdout, stderr, code := e.run("gh pr view 1 --json " + strings.Join(prFields, ","))
	if code != 0 {
		t.Fatalf("status %d: %s", code, stderr)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatal(err)
	}
	for _, f := range prFields {
		if _, ok := got[f]; !ok {
			t.Errorf("--json output lacks %s", f)
		}
	}
	if len(got) != len(prFields) {
		t.Errorf("--json output has %d fields, want %d", len(got), len(prFields))
	}
	e.expect("gh pr view 1 --json files --jq '.files'", `[{"additions":1,"changeType":"MODIFIED","deletions":1,"path":"README.md"}]`+"\n", "", 0)
	e.expect("gh pr view 1 --json commits --jq '.commits[0] | [.oid[:4], .messageHeadline, .authors[0].login, .authors[0].email] | @tsv'",
		"cccc\tAdd\tmonalisa\tmona@example.com\n", "", 0)
	e.expect("gh pr view 1 --json statusCheckRollup --jq '.statusCheckRollup[] | [.__typename, (.name // .context), (.conclusion // .state)] | @tsv'",
		"CheckRun\tbuild\tSUCCESS\nStatusContext\tci/legacy\tPENDING\n", "", 0)
	e.expect("gh pr view 1 --json author --jq .author", `{"id":"U_1001","is_bot":false,"login":"monalisa","name":"Mona Lisa Octocat"}`+"\n", "", 0)
}

func TestPRDiff(t *testing.T) {
	e := newTestEnv(t)
	one, _, _ := seedPulls(e)
	e.expect("gh pr diff 1", one.Diff, "", 0)
	e.expect("gh pr diff", one.Diff, "", 0)
	e.expect("gh pr diff --patch 1", one.Patch, "", 0)
	e.expect("gh pr diff --name-only 1", "README.md\ngen/out.yml\n", "", 0)
	e.expect("gh pr diff --name-only --patch 1", "README.md\ngen/out.yml\n", "", 0)
	e.expect("gh pr diff 1 -e '*.yml'", "diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n@@ -1 +1 @@\n-old\n+new\n", "", 0)
	e.expect("gh pr diff 1 --exclude 'gen/*' --name-only", "README.md\n", "", 0)
	e.expect("gh pr diff 1 --exclude README.md --exclude out.yml", "", "", 0)
	e.expect("gh pr diff 1 --color never | head -1", "diff --git a/README.md b/README.md\n", "", 0)
	e.expect("gh pr diff 1 --color always | head -2",
		"\x1b[1;37mdiff --git a/README.md b/README.md\x1b[m\n\x1b[1;37m--- a/README.md\x1b[m\n", "", 0)

	one.Diff = "diff --git a/x b/x\n+evil\x1b]0;title\x07\n"
	e.expect("gh pr diff 1", "", "the diff contains terminal escape sequences; pass --allow-escape-sequences to output it anyway\n", 1)
	e.expect("gh pr diff 1 --allow-escape-sequences", one.Diff, "", 0)
	e.expect("gh pr diff 1 --color always", "\x1b[1;37mdiff --git a/x b/x\x1b[m\n\x1b[32m+evil^[]0;title^G\x1b[m\n", "", 0)
	one.Diff = "diff --git a/x b/\x1b[31mevil\n"
	e.expect("gh pr diff 1 --name-only", "^[[31mevil\n", "", 0)

	e.expect("gh pr diff 99", "", "GraphQL: Could not resolve to a PullRequest with the number of 99. (repository.pullRequest)\n", 1)
	e.expect("gh pr diff -R octo/hello", "", "~argument required when using the `--repo` flag\n\nUsage:", 1)
	e.expect("gh pr diff 1 --color sometimes", "", "~invalid argument \"sometimes\" for \"--color\" flag", 1)
	e.expect("gh pr diff 1 --web", "", "~--web is not supported in AgentFS", 1)
}

func TestPRDiffOutputLimit(t *testing.T) {
	e := newTestEnv(t, func(c *Config) { c.MaxOutput = 64 })
	one, _, _ := seedPulls(e)
	one.Diff = strings.Repeat("+line\n", 100)
	e.expect("gh pr diff 1", "", "the pull request diff exceeds the 64 byte output limit; use --name-only or --exclude to narrow it\n", 1)
}

func TestPRChecks(t *testing.T) {
	e := newTestEnv(t)
	one, two, three := seedPulls(e)
	start := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	end := start.Add(90 * time.Second)
	e.server.AddCheck(e.repo, one.HeadSHA, fakegithub.Check{Name: "build", Workflow: "CI", Event: "push", Status: "COMPLETED",
		Conclusion: "SUCCESS", URL: "https://ci/build", StartedAt: &start, CompletedAt: &end, Required: true})
	e.server.AddCheck(e.repo, one.HeadSHA, fakegithub.Check{Kind: "StatusContext", Name: "deploy", State: "SUCCESS",
		Description: "Deployed", URL: "https://deploy", StartedAt: &start})
	e.expect("gh pr checks 1", "build\tpass\t1m30s\thttps://ci/build\t\ndeploy\tpass\t0\thttps://deploy\tDeployed\n", "", 0)
	e.expect("gh pr checks", "~build\tpass", "", 0)
	e.expect("gh pr checks 1 --required", "build\tpass\t1m30s\thttps://ci/build\t\n", "", 0)
	e.expect("gh pr checks 1 --json name,bucket,state,workflow,event,startedAt,completedAt,link,description --jq '.[0]'",
		`{"bucket":"pass","completedAt":"2026-01-02T03:01:30Z","description":"","event":"push","link":"https://ci/build","name":"build","startedAt":"2026-01-02T03:00:00Z","state":"SUCCESS","workflow":"CI"}`+"\n", "", 0)
	e.expect("gh pr checks 1 --json name,startedAt --jq '.[1]'", `{"name":"deploy","startedAt":"0001-01-01T00:00:00Z"}`+"\n", "", 0)
	e.expect(`gh pr checks 1 --json name,bucket --template '{{range .}}{{.name}}={{.bucket}} {{end}}'`, "build=pass deploy=pass ", "", 0)

	// Pending exits 8, failing exits 1; --json reports without them.
	e.server.AddCheck(e.repo, two.HeadSHA, fakegithub.Check{Name: "slow", Status: "IN_PROGRESS", StartedAt: &start})
	e.expect("gh pr checks 2", "slow\tpending\t0\t\t\n", "", 8)
	e.expect("gh pr checks 2 --json bucket --jq '.[].bucket'", "pending\n", "", 0)
	e.server.AddCheck(e.repo, two.HeadSHA, fakegithub.Check{Name: "test", Status: "COMPLETED", Conclusion: "FAILURE", StartedAt: &end, CompletedAt: &end})
	e.expect("gh pr checks 2", "test\tfail\t0\t\t\nslow\tpending\t0\t\t\n", "", 1)
	e.expect("gh pr checks 2 --required", "", "no required checks reported on the 'fix' branch\n", 1)
	e.expect("gh pr checks 3", "", "no checks reported on the 'docs' branch\n", 1)
	three.HeadSHA = ""
	e.expect("gh pr checks 3", "", "no commit found on the pull request\n", 1)

	e.expect("gh pr checks 1 --watch", "", "~--watch is not supported in AgentFS", 1)
	e.expect("gh pr checks 1 --fail-fast", "", "~cannot use `--fail-fast` flag without `--watch` flag\n", 1)
	e.expect("gh pr checks 1 -i 5", "", "~cannot use `--interval` flag without `--watch` flag\n", 1)
	e.expect("gh pr checks 1 --watch --json name", "", "~cannot use `--watch` with `--json` flag\n", 1)
	e.expect("gh pr checks -R octo/hello", "", "~argument required when using the `--repo` flag\n", 1)
	e.expect("gh pr checks 1 --web", "", "~--web is not supported in AgentFS", 1)
	e.expect("gh pr checks 99", "", "GraphQL: Could not resolve to a PullRequest with the number of 99. (repository.pullRequest)\n", 1)
}

func TestPRChecksDeduplicates(t *testing.T) {
	// gh keeps the most recent run of each check name, workflow and event.
	e := newTestEnv(t)
	one, _, _ := seedPulls(e)
	early := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	late := early.Add(time.Hour)
	e.server.AddCheck(e.repo, one.HeadSHA, fakegithub.Check{Name: "lint", Workflow: "CI", Status: "COMPLETED", Conclusion: "FAILURE", StartedAt: &early, CompletedAt: &early})
	e.server.AddCheck(e.repo, one.HeadSHA, fakegithub.Check{Name: "lint", Workflow: "CI", Status: "COMPLETED", Conclusion: "SUCCESS", StartedAt: &late, CompletedAt: &late})
	e.server.AddCheck(e.repo, one.HeadSHA, fakegithub.Check{Name: "lint", Workflow: "Nightly", Status: "COMPLETED", Conclusion: "CANCELLED", StartedAt: &early, CompletedAt: &early})
	e.expect("gh pr checks 1", "lint\tpass\t0\t\t\nlint\tfail\t0\t\t\n", "", 0)
}

func TestPRChecksPagination(t *testing.T) {
	e := newTestEnv(t)
	one, _, _ := seedPulls(e)
	for i := 0; i < 150; i++ {
		e.server.AddCheck(e.repo, one.HeadSHA, fakegithub.Check{Name: "job" + strings.Repeat("x", i%3) + string(rune('a'+i%26)) + string(rune('a'+i/26)), Status: "COMPLETED", Conclusion: "SUCCESS"})
	}
	e.expect("gh pr checks 1 --json name --jq length", "150\n", "", 0)
	e.expect("gh pr view 1 --json statusCheckRollup --jq '.statusCheckRollup | length'", "150\n", "", 0)
}

func TestPRStatus(t *testing.T) {
	e := newTestEnv(t)
	one, two, _ := seedPulls(e)
	start := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	e.server.AddCheck(e.repo, one.HeadSHA, fakegithub.Check{Name: "build", Status: "COMPLETED", Conclusion: "SUCCESS", StartedAt: &start, CompletedAt: &start})
	e.server.AddCheck(e.repo, two.HeadSHA, fakegithub.Check{Name: "build", Status: "COMPLETED", Conclusion: "FAILURE", StartedAt: &start, CompletedAt: &start})
	e.server.AddCheck(e.repo, two.HeadSHA, fakegithub.Check{Name: "test", Status: "COMPLETED", Conclusion: "SUCCESS", StartedAt: &start, CompletedAt: &start})
	one.ReviewDecision = "APPROVED"
	e.server.AddReview(e.repo, 1, "hubot", "APPROVED", "")
	one.AutoMerge, one.AutoMergeBy = "MERGE", "monalisa"
	e.expect("gh pr status", `
Relevant pull requests in octo/hello

Current branch
  #1  Add feature now [feature]
  ✓ Checks passing ✓ 1 Approved ✓ Auto-merge enabled

Created by you
  #1  Add feature now [feature]
  ✓ Checks passing ✓ 1 Approved ✓ Auto-merge enabled

Requesting a code review from you
  #2  Fix bug [fix]
  × 1/2 checks failing - Review required

`, "", 0)
	one.Mergeable, two.Mergeable = "CONFLICTING", "UNKNOWN"
	e.expect("gh pr status --conflict-status", "~  #2  Fix bug [fix]\n  × 1/2 checks failing - Review required ! Merge conflict status unknown\n", "", 0)
	e.expect("gh pr status -c", "~  ✓ Checks passing ✓ 1 Approved × Merge conflicts ✓ Auto-merge enabled\n", "", 0)

	e.expect("gh pr status -R octo/hello", "~\nRelevant pull requests in octo/hello\n\nCreated by you\n", "", 0)
	e.expect("gh pr status --json number,title --jq '.currentBranch.number, (.createdBy | map(.number)), (.needsReview | map(.number))'",
		"1\n[1]\n[2]\n", "", 0)
	e.expect("gh pr status --json number --template '{{range .needsReview}}{{.number}}{{end}}'", "2", "", 0)
	e.expect("gh pr status --json state,statusCheckRollup --jq '.needsReview[0].statusCheckRollup | length'", "2\n", "", 0)
	e.expect("gh pr status extra", "", "~unknown argument \"extra\"", 1)

	queries := e.server.SearchQueries()
	for _, q := range queries {
		if !strings.Contains(q, "repo:octo/hello") {
			t.Errorf("status search %q is not scoped to the repository", q)
		}
	}
}

func TestPRStatusMoreAndClosed(t *testing.T) {
	e := newTestEnv(t)
	for i := 0; i < 12; i++ {
		e.server.AddPull(e.repo, "b"+string(rune('a'+i)), "Change", "")
	}
	current := e.server.AddPull(e.repo, "feature", "Done", "")
	current.State = "CLOSED"
	stdout, _, code := e.run("gh pr status")
	if code != 0 || !strings.Contains(stdout, "  #13  Done [feature] - Closed\n") || !strings.Contains(stdout, "  And 2 more\n") {
		t.Errorf("status output:\n%s", stdout)
	}
}

func TestPRReadHelp(t *testing.T) {
	e := newTestEnv(t)
	e.expect("gh pr list --help", "~Filter by GitHub App author", "", 0)
	e.expect("gh pr checks --help", "~Additional exit codes:\n\t8: Checks pending", "", 0)
	e.expect("gh pr diff --help", "~--allow-escape-sequences", "", 0)
	e.expect("gh pr view --help", "~-c, --comments", "", 0)
	e.expect("gh pr status --help", "~-c, --conflict-status", "", 0)
}
