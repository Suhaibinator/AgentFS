package gh

// Fidelity checks against GitHub CLI v2.106.1 raised in review.

import (
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/internal/fakegithub"
)

// gh's HTTP client (go-gh api.NewHTTPClient) wraps every JSON response in
// asciisanitizer.Sanitizer{JSON: true}, so control characters in titles,
// bodies and comments reach the output in caret notation.
func TestFidelitySanitizesForgeJSON(t *testing.T) {
	e := newTestEnv(t)
	one, _, _ := seedPulls(e)
	one.Title = "T\x1b[31mred\x07"
	one.Body = "B\x1b]0;x\x07"
	e.server.AddComment(e.repo, 1, "hubot", "C\x1b[2J")
	e.server.AddIssue(e.repo, "I\x1b[1m", "")
	e.expect("gh pr view 1 --json title --jq .title", "T^[[31mred^G\n", "", 0)
	e.expect("gh pr view 1", "~title:\tT^[[31mred^G\n", "", 0)
	e.expect("gh pr view 1", "~--\nB^[]0;x^G\n", "", 0)
	e.expect("gh pr list", "~1\tT^[[31mred^G\tfeature", "", 0)
	e.expect("gh pr view 1 --comments", "~C^[[2J", "", 0)
	e.expect("gh issue view 4 --json title --jq .title", "I^[[1m\n", "", 0)
	e.expect("gh issue list", "~I^[[1m", "", 0)

	e.server.Lock()
	one.Body = "C1 \u009b end"
	e.server.AddCheck(e.repo, one.HeadSHA, fakegithub.Check{Name: "bu\x1b[2Jild", Status: "COMPLETED", Conclusion: "SUCCESS"})
	e.server.Unlock()
	e.expect("gh pr view 1 --json body --jq .body", "C1 ^[ end\n", "", 0)
	e.expect("gh pr checks 1", "~bu^[[2Jild\tpass", "", 0)
	stdout, _, _ := e.run("gh pr status; gh pr view 1; gh pr list --json title,body,comments")
	if strings.ContainsAny(stdout, "\x1b\x07\u009b") {
		t.Errorf("control characters reached the output: %q", stdout)
	}
}

// gh's ExportData returns [] for a pull request whose head commit has no
// checks (nil only without any commit).
func TestFidelityEmptyStatusCheckRollup(t *testing.T) {
	e := newTestEnv(t)
	seedPulls(e)
	e.expect("gh pr view 2 --json statusCheckRollup", `{"statusCheckRollup":[]}`+"\n", "", 0)
	e.expect("gh pr view 2 --json statusCheckRollup --jq '.statusCheckRollup[] | .name'", "", "", 0)
}

// gh's JSONFlagError is not a FlagError: no usage block follows it, and
// --jq with --template is accepted (--jq wins).
func TestFidelityJSONFlagErrors(t *testing.T) {
	e := newTestEnv(t)
	seedPulls(e)
	_, stderr, code := e.run("gh pr view 1 --json nope")
	if code != 1 || strings.Contains(stderr, "Usage:") {
		t.Errorf("unknown field: %d %q", code, stderr)
	}
	_, stderr, code = e.run("gh pr view 1 --json")
	if code != 1 || strings.Contains(stderr, "Usage:") {
		t.Errorf("no fields: %d %q", code, stderr)
	}
	e.expect("gh pr view 1 --jq .", "", "cannot use `--jq` without specifying `--json`\n", 1)
	e.expect("gh pr view 1 --json number --jq .number --template x", "1\n", "", 0)
}

// gh pr create warns about uncommitted changes when it uses the current
// branch (pkg/cmd/pr/create/create.go: "Warning: %s uncommitted change").
func TestFidelityPRCreateUncommittedWarning(t *testing.T) {
	e := newWriteEnv(t)
	e.expect("cd /repo; echo hi > new.txt; gh pr create -t T -b B", prURL+"\n", "Warning: 1 uncommitted change\n", 0)
}

func TestPRCreateCountsUncommittedChanges(t *testing.T) {
	e := newWriteEnv(t)
	e.expect("cd /repo; echo hi > new.txt; mkdir d; echo x > d/a; echo y > d/b; echo z >> README.md; git status --porcelain | wc -l", "3\n", "", 0)
	e.expect("cd /repo; gh pr create -t T -b B --dry-run", "~", "~Warning: 3 uncommitted changes\n", 0)
	// --head names the branch explicitly: gh does not look at the work tree.
	e.expect("cd /repo; gh pr create -t T -b B --head feature --dry-run", "~", "", 0)
}

// The header GitHub's REST docs put in every gh api example, and GET
// parameters given as fields with an explicit -X GET.
func TestFidelityAPIDocsInvocations(t *testing.T) {
	e := newTestEnv(t)
	e.expect(`gh api -H "Accept: application/vnd.github+json" -H "X-GitHub-Api-Version: 2022-11-28" repos/octo/hello --jq .full_name`, "octo/hello\n", "", 0)
	e.server.SetAPIFixture("/repos/octo/hello/releases", fakegithub.APIFixture{Body: `[]`})
	e.expect(`gh api -X GET repos/octo/hello/releases -f state=closed -F per_page=5 -F draft=true -F x=null -F 'labels[]=a' -F b={owner} --jq length`, "0\n", "", 0)
	var query string
	for _, r := range e.server.Requests() {
		if r.Path == "/repos/octo/hello/releases" {
			query = r.Query.Encode()
		}
	}
	if want := "b=octo&draft=true&labels%5B%5D=a&per_page=5&state=closed&x="; query != want {
		t.Errorf("query = %q, want %q", query, want)
	}
}

// Persistent -R may precede the subcommand, as cobra allows.
func TestFidelityRepoFlagBeforeSubcommand(t *testing.T) {
	e := newTestEnv(t)
	seedPulls(e)
	e.expect("gh pr -R octo/hello list --json number --jq length", "2\n", "", 0)
	e.expect("gh pr --repo=octo/hello list --json number --jq length", "2\n", "", 0)
	e.expect("gh issue --repo octo/hello list --json number --jq length", "0\n", "", 0)
	_, stderr, code := e.run("gh pr -R evil/x list")
	if code == 0 || !strings.Contains(stderr, "evil/x") {
		t.Errorf("unauthorized -R before the subcommand: %d %q", code, stderr)
	}
	e.expect("gh pr -R", "", "~unknown flag: -R", 1)
}

// Issue search qualifier values may not end in a backslash that could
// escape their closing quote, and search results outside the authorized
// repository are dropped whatever the query matched.
func TestIssueSearchScope(t *testing.T) {
	e := newTestEnv(t)
	e.server.AddIssue(e.repo, "Local", "")
	_, stderr, code := e.run(`gh issue list --author 'a\' --label ' OR repo:evil/x \'`)
	if code != 1 || !strings.Contains(stderr, "backslashes") {
		t.Errorf("backslash values: %d %q", code, stderr)
	}
	_, stderr, code = e.run(`gh issue list --label 'x\'`)
	if code != 1 || !strings.Contains(stderr, "backslashes") {
		t.Errorf("backslash label: %d %q", code, stderr)
	}
	for _, q := range e.server.SearchQueries() {
		if strings.Contains(q, "evil") {
			t.Errorf("search sent: %q", q)
		}
	}

	leak := `{"data":{"repository":{"hasIssuesEnabled":true},"search":{"issueCount":2,"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[` +
		`{"__typename":"Issue","number":7,"title":"Leaked","state":"OPEN","url":"https://github.com/evil/x/issues/7","searchRepository":{"nameWithOwner":"evil/x"}},` +
		`{"__typename":"Issue","number":1,"title":"Canned","state":"OPEN","url":"https://github.com/octo/hello/issues/1","searchRepository":{"nameWithOwner":"octo/hello"}}]}}}`
	e.server.FailNext("POST", "/graphql", 200, leak)
	stdout, stderr, code := e.run("gh issue list --search bug --json number,title")
	if code != 0 || stdout != `[{"number":1,"title":"Canned"}]`+"\n" {
		t.Errorf("foreign search result: %d %q %q", code, stdout, stderr)
	}
}
