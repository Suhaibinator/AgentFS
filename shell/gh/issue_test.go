package gh

// The fixtures in testdata/cli are copied unchanged from GitHub CLI v2.106.1
// (MIT License, Copyright (c) 2019 GitHub Inc., github.com/cli/cli
// pkg/cmd/issue/list/fixtures and pkg/cmd/issue/view/fixtures), and the
// expected non-terminal output follows that release's tests
// (pkg/cmd/issue/list/list_test.go, pkg/cmd/issue/view/view_test.go,
// pkg/cmd/issue/close/close_test.go and pkg/cmd/issue/reopen/reopen_test.go).

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/internal/fakegithub"
	"github.com/Suhaibinator/AgentFS/scm"
)

func cliFixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("testdata/cli/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// serveGraphQL answers the next GraphQL requests with the given bodies, in
// order, as cli/cli's httpmock registry does.
func (e *testEnv) serveGraphQL(bodies ...string) {
	for _, body := range bodies {
		e.server.FailNext("POST", "/graphql", 200, body)
	}
}

const emptyProjectItems = `{ "data": { "repository": { "issue": { "projectItems": { "totalCount": 0, "nodes": [] } } } } }`

const v2ProjectItems = `{ "data": { "repository": { "issue": {
	"projectItems": {
		"totalCount": 2,
		"nodes": [
			{ "id": "NO_STATUS_ITEM", "project": { "id": "PROJECT1", "title": "v2 Project 1" }, "status": { "optionId": "", "name": "" } },
			{ "id": "DONE_STATUS_ITEM", "project": { "id": "PROJECT2", "title": "v2 Project 2" }, "status": { "optionId": "PROJECTITEMFIELD1", "name": "Done" } }
		]
	} } } } }`

func rawIssue(fields map[string]string, body string) string {
	var b strings.Builder
	for _, key := range []string{"title", "state", "author", "labels", "comments", "assignees", "projects", "milestone",
		"issue-type", "parent", "sub-issues", "sub-issues-completed", "blocked-by", "blocking", "number"} {
		fmt.Fprintf(&b, "%s:\t%s\n", key, fields[key])
	}
	return b.String() + "--\n" + body + "\n"
}

func TestIssueListMatchesGitHubCLIFixture(t *testing.T) {
	e := newTestEnv(t)
	e.serveGraphQL(cliFixture(t, "issueList.json"))
	e.expect("gh issue list",
		"1\t\tnumber won\tlabel\t2022-08-24T22:01:12Z\n"+
			"2\t\tnumber too\tlabel\t2022-07-20T19:01:12Z\n"+
			"4\t\tnumber fore\tlabel\t2020-01-26T19:01:12Z\n", "", 0)
	requests := e.server.Requests()
	if len(requests) != 1 || requests[0].Operation != "IssueList" {
		t.Fatalf("requests = %+v", requests)
	}
	v := requests[0].Variables
	if v["owner"] != "octo" || v["repo"] != "hello" || v["limit"] != 30.0 || fmt.Sprint(v["states"]) != "[OPEN]" {
		t.Errorf("variables = %v", v)
	}
	if !strings.Contains(requests[0].Body, "labels(first:100){nodes{id,name,description,color},totalCount}") ||
		!strings.Contains(requests[0].Body, "fragment issue on Issue {number,title,url,state,updatedAt,labels") {
		t.Errorf("query = %s", requests[0].Body)
	}
}

func TestIssueViewMatchesGitHubCLIFixtures(t *testing.T) {
	for _, tc := range []struct {
		fixture, projects, want string
	}{
		{"issueView_preview.json", emptyProjectItems, rawIssue(map[string]string{
			"title": "ix of coins", "state": "OPEN", "author": "marseilles", "comments": "9", "number": "123",
		}, "**bold story**")},
		{"issueView_previewWithMetadata.json", v2ProjectItems, rawIssue(map[string]string{
			"title": "ix of coins", "state": "OPEN", "author": "marseilles", "comments": "9", "number": "123",
			"labels":    "Closed: Duplicate, Closed: Won't Fix, help wanted, Status: In Progress, Type: Bug",
			"assignees": "marseilles, monaco", "milestone": "uluru",
			"projects": "v2 Project 1 (No Status), v2 Project 2 (Done), Project 1 (column A), Project 2 (column B), Project 3 (column C), Project 4 (Awaiting triage)",
		}, "**bold story**")},
		{"issueView_previewWithEmptyBody.json", emptyProjectItems, rawIssue(map[string]string{
			"title": "ix of coins", "state": "OPEN", "author": "marseilles", "labels": "tarot", "comments": "9", "number": "123",
		}, "")},
		{"issueView_previewClosedState.json", emptyProjectItems, rawIssue(map[string]string{
			"title": "ix of coins", "state": "CLOSED", "author": "marseilles", "labels": "tarot", "comments": "9", "number": "123",
		}, "**bold story**")},
		{"issueView_previewSingleComment.json", emptyProjectItems, rawIssue(map[string]string{
			"title": "some title", "state": "OPEN", "author": "marseilles", "comments": "6", "number": "123",
		}, "some body")},
	} {
		e := newTestEnv(t)
		e.serveGraphQL(cliFixture(t, tc.fixture), tc.projects)
		e.expect("gh issue view 123", tc.want, "", 0)
		if ops := e.server.Operations(); !slices.Equal(ops, []string{"IssueByNumber", "IssueProjectItems"}) {
			t.Errorf("%s: operations %q", tc.fixture, ops)
		}
	}

	// With --comments, only the comments print; the hidden one is omitted.
	// The first page's comment is kept, as gh keeps it.
	e := newTestEnv(t)
	e.serveGraphQL(cliFixture(t, "issueView_previewSingleComment.json"), cliFixture(t, "issueView_previewFullComments.json"), emptyProjectItems)
	comment := func(author, association string, edited bool, body string) string {
		return fmt.Sprintf("author:\t%s\nassociation:\t%s\nedited:\t%t\nstatus:\tnone\n--\n%s\n--\n", author, association, edited, body)
	}
	e.expect("gh issue view 123 --comments",
		comment("marseilles", "collaborator", false, "Comment 5")+
			comment("monalisa", "none", true, "Comment 1")+
			comment("johnnytest", "contributor", false, "Comment 2")+
			comment("elvisp", "member", false, "Comment 3")+
			comment("loislane", "owner", false, "Comment 4")+
			comment("marseilles", "collaborator", false, "Comment 5"), "", 0)
	if ops := e.server.Operations(); !slices.Equal(ops, []string{"IssueByNumber", "CommentsForIssue", "IssueProjectItems"}) {
		t.Errorf("operations %q", ops)
	}
	e.expect("gh issue view 123 --comments 3", "", "~accepts 1 arg(s), received 2", 1)
}

// seedIssues builds a repository with issues covering every field.
func seedIssues(e *testEnv) (first, second, third *fakegithub.Issue, pull *fakegithub.Pull) {
	s, repo := e.server, e.repo
	s.AddUser("hubot", "")
	s.AddUser("octocat", "The Octocat")
	s.AddBot("dependabot[bot]")
	s.AddLabel(repo, "bug", "Something isn't working", "d73a4a")
	s.AddLabel(repo, "UI", "", "c5def5")
	s.AddLabel(repo, "help wanted", "Extra attention", "008672")
	s.AddMilestone(repo, "v1")
	first = s.AddIssue(repo, "First  issue\n", "Crash on start")
	second = s.AddIssue(repo, "Second", "Mentions @hubot")
	second.Labels, second.Assignees, second.Milestone = []string{"UI", "bug"}, []string{"monalisa", "octocat"}, "v1"
	second.Author, second.Type, second.Parent = "hubot", "Bug", first.Number
	second.Reactions = map[string]int{"HEART": 2}
	second.Projects = []fakegithub.IssueProject{{Title: "Roadmap", Status: "Todo"}, {Title: "Triage"}}
	third = s.AddIssue(repo, "Third", "")
	third.State, third.StateReason, third.Author = "CLOSED", "NOT_PLANNED", "dependabot[bot]"
	closedAt := third.CreatedAt.Add(time.Minute)
	third.ClosedAt = &closedAt
	first.SubIssues, first.BlockedBy = []int{second.Number, third.Number}, []int{third.Number}
	second.Blocking = []int{third.Number}
	c := s.AddComment(repo, second.Number, "octocat", "Looks good")
	c.Association = "MEMBER"
	s.CommentExtra(c).Edited = true
	s.CommentExtra(c).Reactions = map[string]int{"THUMBS_UP": 1}
	spam := s.AddComment(repo, second.Number, "hubot", "spam")
	s.CommentExtra(spam).MinimizedReason = "spam"
	s.AddComment(repo, second.Number, "monalisa", "Thanks")
	pull = s.AddPull(repo, "feature", "A pull request", "PR body")
	return first, second, third, pull
}

func TestIssueList(t *testing.T) {
	e := newTestEnv(t)
	first, second, third, _ := seedIssues(e)
	upd := func(i *fakegithub.Issue) string { return i.UpdatedAt.Format(time.RFC3339) }
	firstRow := "1\tOPEN\tFirst issue\t\t" + upd(first) + "\n"
	secondRow := "2\tOPEN\tSecond\tUI, bug\t" + upd(second) + "\n"
	thirdRow := "3\tCLOSED\tThird\t\t" + upd(third) + "\n"
	e.expect("gh issue list", secondRow+firstRow, "", 0)
	e.expect("gh issue ls -s closed", thirdRow, "", 0)
	e.expect("gh issue list --state all -L 2", thirdRow+secondRow, "", 0)
	e.expect("gh issue list -A hubot", secondRow, "", 0)
	e.expect("gh issue list --assignee @me", secondRow, "", 0)
	e.expect("gh issue list --mention hubot", secondRow, "", 0)
	e.expect("gh issue list --app dependabot -s all", "", "", 0)
	e.expect("gh issue list -s all --author app/dependabot", "", "", 0)
	e.expect("gh issue list -A x --app y", "", "~specify only `--author` or `--app`", 1)
	e.expect("gh issue list -L 0", "", "~invalid limit: 0\n\nUsage:  gh issue list [flags]", 1)
	e.expect("gh issue list -s merged", "", "~invalid argument \"merged\" for \"-s, --state\" flag: valid values are {open|closed|all}", 1)
	e.expect("gh issue list extra", "", "~unknown argument \"extra\"", 1)

	// Labels, milestones, types and --search use the search API, scoped to
	// the repository with gh's advanced search syntax.
	e.server.ResetRequests()
	e.expect("gh issue list -l BUG", secondRow, "", 0)
	e.expect("gh issue list --search crash", firstRow, "", 0)
	e.expect("gh issue list -S 'crash OR mentions' -s all -l bug -m 1 -a octocat", "", "", 0)
	e.expect("gh issue list --type Bug", secondRow, "", 0)
	var queries []string
	for _, r := range e.server.Requests() {
		if r.Operation == "IssueSearch" {
			queries = append(queries, fmt.Sprint(r.Variables["query"]))
			if r.Variables["type"] != "ISSUE" {
				t.Errorf("search type = %v", r.Variables["type"])
			}
		}
	}
	want := []string{
		"label:BUG repo:octo/hello state:open type:issue",
		"( crash ) repo:octo/hello state:open type:issue",
		"( crash OR mentions ) assignee:octocat label:bug milestone:v1 repo:octo/hello type:issue",
		"( type:Bug ) repo:octo/hello state:open type:issue",
	}
	if !slices.Equal(queries, want) {
		t.Errorf("search queries:\n got %q\nwant %q", queries, want)
	}
	e.expect("gh issue list -S 'is:closed'", thirdRow, "", 0)
	e.expect("gh issue list -m 9", "", "no milestone found with number '9'\n", 1)

	// Searches cannot leave the repository.
	e.server.ResetRequests()
	for _, search := range []string{"repo:evil/x", "REPO:evil/x", "(repo:evil/x)", "is:open,repo:evil/x", "org:evil", "user:evil", "owner:evil", "-repo:x/y"} {
		e.expect("gh issue list --search '"+search+"'", "", "~is not allowed: searches are limited to the current repository", 1)
	}
	for _, search := range []string{"x ) OR ( y", "x )", "( x", `"x`, `\"x ) OR ( y`} {
		e.expect("gh issue list --search '"+search+"'", "", "~search query", 1)
	}
	e.expect("gh issue list -S 'is:pr'", "", "cannot use pull request search qualifiers with `gh issue list`; use `gh pr list` instead\n", 1)
	e.expect("gh issue list --type pr", "", "~cannot use pull request search qualifiers", 1)
	if n := len(e.server.Requests()); n != 0 {
		t.Errorf("rejected searches sent %d requests", n)
	}

	// Empty results print nothing and succeed, as gh does without a
	// terminal; --json prints [].
	e2 := newTestEnv(t)
	e2.expect("gh issue list", "", "", 0)
	e2.expect("gh issue list -l bug", "", "", 0)
	e2.expect("gh issue list --json number", "[]\n", "", 0)

	// --json, --jq and --template.
	e.expect("gh issue list --json number,title,state,labels",
		fmt.Sprintf(`[{"labels":[{"id":"LA_%[1]d_ui","name":"UI","description":"","color":"c5def5"},{"id":"LA_%[1]d_bug","name":"bug","description":"Something isn't working","color":"d73a4a"}],"number":2,"state":"OPEN","title":"Second"},`, e.repo.ID)+
			`{"labels":[],"number":1,"state":"OPEN","title":"First  issue\n"}]`+"\n", "", 0)
	e.expect("gh issue list -s all --json author --jq '.[].author'",
		`{"is_bot":true,"login":"app/dependabot"}`+"\n"+`{"id":"U_1004","is_bot":false,"login":"hubot","name":""}`+"\n"+
			`{"id":"U_1001","is_bot":false,"login":"monalisa","name":"Mona Lisa Octocat"}`+"\n", "", 0)
	e.expect("gh issue list --json number,title --template '{{range .}}{{tablerow (printf \"#%v\" .number) .title}}{{end}}'",
		"#2  Second\n#1  First  is...\n", "", 0)
	e.expect("gh issue list --json bogus", "", "~Unknown JSON field: \"bogus\"\nAvailable fields:\n  assignees\n  author\n  blockedBy\n  blocking\n  body\n  closed\n  closedAt\n  closedByPullRequestsReferences\n  comments\n", 1)
	e.expect("gh issue list --json", "", "~Specify one or more comma-separated fields for `--json`:\n  assignees\n", 1)
	e.expect("gh issue list --json number --jq '[limit(1e9; repeat(1))]'", "", "~jq expression exceeded", 1)
	e.expect("gh issue list --web", "", "~--web is not supported in AgentFS", 1)

	// Disabled issues.
	e.server.IssueSettings(e.repo).Disabled = true
	e.expect("gh issue list", "", "the 'octo/hello' repository has disabled issues\n", 1)
	e.expect("gh issue list -l bug", "", "the 'octo/hello' repository has disabled issues\n", 1)
}

func TestIssueListRepositorySelection(t *testing.T) {
	e := newTestEnv(t)
	other := e.mount("/other", "acme", "widgets")
	e.server.AddIssue(other, "Widget bug", "")
	e.expect("gh issue list -R acme/widgets --json title --jq '.[].title'", "Widget bug\n", "", 0)
	e.expect("cd / && gh issue list -R github.com/acme/widgets --json number --jq '.[].number'", "1\n", "", 0)
	e.server.ResetRequests()
	e.expect("gh issue list -R evil/repo", "", "repository github.com/evil/repo is not authorized for this session; gh can use mounted repositories and those the host allows\n", 1)
	e.expect("gh issue view https://github.com/evil/repo/issues/1", "", "~is not authorized for this session", 1)
	e.expect("gh issue comment https://github.com/evil/repo/issues/1 -b hi", "", "~is not authorized for this session", 1)
	e.expect("cd /plain && gh issue list", "", "gh is unavailable for this mount: provider \"memory\" does not support GitHub operations\n", 1)
	e.expect("cd / && gh issue list", "", "~not inside a mounted repository", 1)
	if n := len(e.server.Requests()); n != 0 {
		t.Errorf("refused selections sent %d requests", n)
	}
	e.expect("gh issue view https://github.com/acme/widgets/issues/1 --json title -q .title", "Widget bug\n", "", 0)
}

func TestIssueView(t *testing.T) {
	e := newTestEnv(t)
	first, _, _, pull := seedIssues(e)
	e.expect("gh issue view 2", rawIssue(map[string]string{
		"title": "Second", "state": "OPEN", "author": "hubot", "labels": "bug, UI", "comments": "3",
		"assignees": "monalisa (Mona Lisa Octocat), octocat (The Octocat)", "projects": "Roadmap (Todo), Triage (No Status)",
		"milestone": "v1", "issue-type": "Bug", "parent": "octo/hello#1", "blocking": "octo/hello#3", "number": "2",
	}, "Mentions @hubot"), "", 0)
	e.expect("gh issue view '#1'", rawIssue(map[string]string{
		"title": "First  issue\n", "state": "OPEN", "author": "monalisa (Mona Lisa Octocat)", "comments": "0",
		"sub-issues": "octo/hello#2, octo/hello#3", "sub-issues-completed": "1/2", "blocked-by": "octo/hello#3", "number": "1",
	}, "Crash on start"), "", 0)
	e.expect("gh issue view https://github.com/octo/hello/issues/3 --json author,state,stateReason,closed",
		`{"author":{"is_bot":true,"login":"app/dependabot"},"closed":true,"state":"CLOSED","stateReason":"NOT_PLANNED"}`+"\n", "", 0)
	e.expect("gh issue view 2 --comments",
		"author:\toctocat\nassociation:\tmember\nedited:\ttrue\nstatus:\tnone\n--\nLooks good\n--\n"+
			"author:\tmonalisa\nassociation:\tnone\nedited:\tfalse\nstatus:\tnone\n--\nThanks\n--\n", "", 0)

	// A pull request number shows the pull request, as in gh.
	e.expect(fmt.Sprintf("gh issue view %d --json title,state", pull.Number), `{"state":"OPEN","title":"A pull request"}`+"\n", "", 0)
	e.expect(fmt.Sprintf("gh issue view https://github.com/octo/hello/pull/%d --json number", pull.Number), fmt.Sprintf(`{"number":%d}`+"\n", pull.Number), "", 0)

	e.expect("gh issue view 99", "", "GraphQL: Could not resolve to an issue or pull request with the number of 99. (repository.issue)\n", 1)
	e.expect("gh issue view abc", "", "invalid issue format: \"abc\"\n", 1)
	e.expect("gh issue view https://github.com/octo/hello/wiki/1", "", "~invalid issue format", 1)
	e.expect("gh issue view 2 --comments --json title", "", "~specify only one of --comments or --json", 1)
	e.expect("gh issue view", "", "~accepts 1 arg(s), received 0", 1)
	e.expect("gh issue view 1 -w", "", "~--web is not supported", 1)

	// Projects need a scope the token may lack; gh then shows none.
	e.server.IssueSettings(e.repo).ProjectsScopeMissing = true
	stdout, stderr, code := e.run("gh issue view 2")
	if code != 0 || stderr != "" || !strings.Contains(stdout, "projects:\t\n") {
		t.Errorf("view without project scope: %d %q %q", code, stdout, stderr)
	}

	// Every --json field exports with gh's name.
	stdout, stderr, code = e.run("gh issue view 2 --json " + strings.Join(issueFields, ","))
	var exported map[string]json.RawMessage
	if code != 0 || json.Unmarshal([]byte(stdout), &exported) != nil {
		t.Fatalf("--json all: %d %q %q", code, stdout, stderr)
	}
	for _, f := range issueFields {
		if _, ok := exported[f]; !ok {
			t.Errorf("--json %s missing", f)
		}
	}
	for field, want := range map[string]string{
		"assignees":                      `[{"id":"U_1001","login":"monalisa","name":"Mona Lisa Octocat","databaseId":1001},{"id":"U_1005","login":"octocat","name":"The Octocat","databaseId":1005}]`,
		"author":                         `{"id":"U_1004","is_bot":false,"login":"hubot","name":""}`,
		"milestone":                      `{"number":1,"title":"v1","description":"","dueOn":null}`,
		"reactionGroups":                 `[{"content":"HEART","users":{"totalCount":2}}]`,
		"issueType":                      `{"id":"IT_bug","name":"Bug","description":"Bug issues","color":"d73a4a"}`,
		"parent":                         fmt.Sprintf(`{"id":"I_%d_1","number":1,"state":"OPEN","title":"First  issue\n","url":"https://github.com/octo/hello/issues/%d"}`, e.repo.ID, first.Number),
		"blocking":                       fmt.Sprintf(`{"nodes":[{"id":"I_%d_3","number":3,"state":"CLOSED","title":"Third","url":"https://github.com/octo/hello/issues/3"}],"totalCount":1}`, e.repo.ID),
		"blockedBy":                      `{"nodes":[],"totalCount":0}`,
		"subIssuesSummary":               `{"completed":0,"percentCompleted":0,"total":0}`,
		"projectCards":                   `[]`,
		"projectItems":                   `[]`,
		"isPinned":                       `false`,
		"closedAt":                       `null`,
		"closedByPullRequestsReferences": `[]`,
	} {
		if got := string(exported[field]); got != want {
			t.Errorf("%s = %s\n  want %s", field, got, want)
		}
	}
	var comments []map[string]any
	if err := json.Unmarshal(exported["comments"], &comments); err != nil || len(comments) != 3 {
		t.Fatalf("comments = %s", exported["comments"])
	}
	if got, _ := json.Marshal(comments[0]["author"]); string(got) != `{"login":"octocat"}` ||
		comments[0]["includesCreatedEdit"] != true || comments[1]["isMinimized"] != true || comments[1]["minimizedReason"] != "spam" ||
		comments[2]["viewerDidAuthor"] != true || !strings.HasPrefix(fmt.Sprint(comments[0]["url"]), "https://github.com/octo/hello/issues/2#issuecomment-") {
		t.Errorf("comments = %s", exported["comments"])
	}
	if got := string(exported["comments"]); !strings.Contains(got, `"reactionGroups":[{"content":"THUMBS_UP","users":{"totalCount":1}}]`) {
		t.Errorf("comment reactions = %s", got)
	}
	e.expect("gh issue view 2 --json labels --jq '[.labels[].name] | join(\",\")'", "UI,bug\n", "", 0)
	e.expect("gh issue view 2 --json comments --template '{{range .comments}}{{.author.login}}: {{.body}}{{\"\\n\"}}{{end}}'",
		"octocat: Looks good\nhubot: spam\nmonalisa: Thanks\n", "", 0)
}

func TestIssueJSONFieldsAreComplete(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	full := scm.Issue{
		ID: "I_1", Number: 1, Title: "t", Body: "b", State: "CLOSED", StateReason: "COMPLETED", Closed: true, URL: "u",
		Author: scm.IssueAuthor{ID: "U_1", Login: "octo"}, Assignees: []scm.IssueUser{{Login: "a"}}, Labels: []scm.Label{{Name: "l"}},
		Milestone: &scm.Milestone{Title: "m"}, Comments: scm.IssueComments{{Body: "c"}}, ProjectCards: []scm.IssueProjectCard{{}},
		ProjectItems: []scm.IssueProjectItem{{Title: "p"}}, IsPinned: true, CreatedAt: now, UpdatedAt: now, ClosedAt: &now,
		ClosedByPullRequestsReferences: []scm.IssueClosingPullRequest{{Number: 2}}, IssueType: &scm.IssueType{Name: "Bug"},
		Parent: &scm.IssueLink{Number: 3}, SubIssues: scm.IssueLinks{Nodes: []scm.IssueLink{{Number: 4}}, TotalCount: 1},
		BlockedBy: scm.IssueLinks{TotalCount: 0}, Blocking: scm.IssueLinks{TotalCount: 0},
	}
	if missing := MissingJSONFields(full, issueFields); len(missing) > 0 {
		t.Errorf("scm.Issue does not export %q", missing)
	}
	if len(issueFields) != 27 {
		t.Errorf("gh v2.106.1 has 27 issue fields, have %d", len(issueFields))
	}
}

func TestIssueCreate(t *testing.T) {
	e := newTestEnv(t)
	e.server.AddUser("hubot", "")
	e.server.AddLabel(e.repo, "bug", "", "d73a4a")
	e.server.AddLabel(e.repo, "Help Wanted", "", "008672")
	e.server.AddMilestone(e.repo, "v1")

	e.expect("gh issue create --title 'I found a bug' --body 'Nothing works'", "https://github.com/octo/hello/issues/1\n", "", 0)
	e.expect("gh issue new -t T -b B -l bug,'help wanted' -l BUG -a @me,hubot -a monalisa -m V1", "https://github.com/octo/hello/issues/2\n", "", 0)
	e.server.Lock()
	created := e.repo.Issues[2]
	e.server.Unlock()
	if !slices.Equal(created.Labels, []string{"bug", "Help Wanted"}) || !slices.Equal(created.Assignees, []string{"monalisa", "hubot"}) || created.Milestone != "v1" {
		t.Errorf("created issue = %+v", created)
	}
	e.expect("printf 'From the workspace\\n' > notes.md && gh issue create -t T -F notes.md", "https://github.com/octo/hello/issues/3\n", "", 0)
	e.expect("echo 'from stdin' | gh issue create -t T --body-file -", "https://github.com/octo/hello/issues/4\n", "", 0)
	e.server.Lock()
	bodies := []string{e.repo.Issues[3].Body, e.repo.Issues[4].Body}
	e.server.Unlock()
	if !slices.Equal(bodies, []string{"From the workspace\n", "from stdin\n"}) {
		t.Errorf("bodies = %q", bodies)
	}

	before := e.server.Count("POST", "/repos/{owner}/{repo}/issues")
	e.expect("gh issue create -t T", "", "~must provide `--title` and `--body` when not running interactively\n\nUsage:  gh issue create [flags]\n\nFlags:\n  -t, --title string         Supply a title.", 1)
	e.expect("gh issue create -b B", "", "~must provide `--title` and `--body` when not running interactively", 1)
	e.expect("gh issue create", "", "~must provide `--title` and `--body` when not running interactively", 1)
	e.expect("gh issue create --title '' --body B", "", "title can't be blank\n", 1)
	e.expect("gh issue create -t T -F missing.md", "", "open missing.md: no such file or directory\n", 1)
	e.expect("gh issue create -t T -b B -l nope", "", "could not add label: 'nope' not found\n", 1)
	e.expect("gh issue create -t T -b B -a ghost-user", "", "could not assign user: 'ghost-user' not found\n", 1)
	e.expect("gh issue create -t T -b B -a ../x", "", "could not assign user: '../x' not found\n", 1)
	e.expect("gh issue create -t T -b B -m v9", "", "could not add to milestone 'v9': 'v9' not found\n", 1)
	e.expect("gh issue create -t T -b B -a @copilot", "", "assigning Copilot is not supported in AgentFS\n", 1)
	e.expect("gh issue create --recover x.json", "", "~`--recover` only supported when running interactively", 1)
	e.expect("gh issue create -t T -b B -T 'Bug report'", "", "`--template` is not supported when using `--body` or `--body-file`\n", 1)
	e.expect("gh issue create -T 'Bug report'", "", "~must provide `--title` and `--body`", 1)
	for _, flag := range []string{"--project Roadmap", "--type Bug", "--parent 1", "--blocked-by 1", "--blocking 1", "--attach shot.png"} {
		e.expect("gh issue create -t T -b B "+flag, "", "~is not supported by gh issue create in AgentFS", 1)
	}
	e.expect("gh issue create -t T -b B --web", "", "~--web is not supported in AgentFS", 1)
	e.expect("gh issue create -t T -b B -e", "", "~--editor is not supported in AgentFS", 1)
	e.expect("gh issue create -t T -b B extra", "", "~unknown argument \"extra\"", 1)
	if after := e.server.Count("POST", "/repos/{owner}/{repo}/issues"); after != before {
		t.Errorf("refused creates posted %d issues", after-before)
	}

	e.server.IssueSettings(e.repo).Disabled = true
	e.expect("gh issue create -t T -b B", "", "the 'octo/hello' repository has disabled issues\n", 1)

	ro := newTestEnv(t, func(c *Config) { c.ReadOnly = true })
	ro.expect("gh issue create -t T -b B", "", "gh issue create is not allowed: the host has made GitHub read-only for this session\n", 1)
	ro.expect("gh issue comment 1 -b B", "", "gh issue comment is not allowed: the host has made GitHub read-only for this session\n", 1)
	if n := len(ro.server.Requests()); n != 0 {
		t.Errorf("read-only session sent %d requests", n)
	}
}

func TestIssueCreateRetryDoesNotDuplicate(t *testing.T) {
	e := newTestEnv(t)
	other := e.server.AddIssue(e.repo, "Same", "Body") // created before the invocation
	other.Author = "monalisa"
	hubots := e.server.AddIssue(e.repo, "Same", "Body")
	e.server.AddUser("hubot", "")
	hubots.Author = "hubot"
	e.server.SetNow(e.server.Now().Add(time.Hour))
	prepared := e.server.Now()
	script := "gh issue create -t Same -b Body; gh issue create -t Same -b Body"

	// The first attempt creates twice; the first response is lost.
	e.withInvocation("k1", prepared, false)
	e.server.DropResponse("POST", "/repos/octo/hello/issues")
	stdout, _, code := e.run(script)
	if code != 0 || stdout != "https://github.com/octo/hello/issues/4\n" {
		t.Fatalf("first attempt: %d %q", code, stdout)
	}
	if n := e.server.Count("POST", "/repos/{owner}/{repo}/issues"); n != 2 {
		t.Fatalf("first attempt created %d issues", n)
	}
	for _, r := range e.server.Requests() {
		if r.Operation == "IssueList" {
			t.Fatal("a first attempt looked for earlier writes")
		}
	}
	// The retry finds both, oldest first, and creates nothing.
	e.withInvocation("k1", prepared, true)
	e.expect(script, "https://github.com/octo/hello/issues/3\nhttps://github.com/octo/hello/issues/4\n", "", 0)
	if n := e.server.Count("POST", "/repos/{owner}/{repo}/issues"); n != 2 {
		t.Fatalf("retry created more issues: %d", n)
	}
	// A third identical create in the retry is new.
	e.expect("gh issue create -t Same -b Body", "https://github.com/octo/hello/issues/5\n", "", 0)
	// A different body is never matched.
	e.withInvocation("k1", prepared, true)
	e.expect("gh issue create -t Same -b Other", "https://github.com/octo/hello/issues/6\n", "", 0)
	// Issues from before the prepare time (less the skew) never match.
	e.withInvocation("k2", e.server.Now().Add(time.Hour), true)
	e.expect("gh issue create -t Same -b Body", "https://github.com/octo/hello/issues/7\n", "", 0)
}

func TestIssueComment(t *testing.T) {
	e := newTestEnv(t)
	_, _, _, pull := seedIssues(e)
	commentURL := func(number int) string {
		e.server.Lock()
		defer e.server.Unlock()
		comments := e.repo.Comments[number]
		return e.server.CommentURL(e.repo, number, comments[len(comments)-1])
	}
	stdout, stderr, code := e.run("gh issue comment 1 --body 'Hi from GitHub CLI'")
	if code != 0 || stderr != "" || stdout != commentURL(1)+"\n" || !strings.HasPrefix(stdout, "https://github.com/octo/hello/issues/1#issuecomment-") {
		t.Fatalf("comment: %d %q %q", code, stdout, stderr)
	}
	e.expect("printf 'from a file' > c.md && gh issue comment '#1' -F c.md", "~#issuecomment-", "", 0)
	e.expect("echo piped | gh issue comment https://github.com/octo/hello/issues/1 --body-file -", "~#issuecomment-", "", 0)
	e.server.Lock()
	var bodies []string
	for _, c := range e.repo.Comments[1] {
		bodies = append(bodies, c.Body)
	}
	e.server.Unlock()
	if !slices.Equal(bodies, []string{"Hi from GitHub CLI", "from a file", "piped\n"}) {
		t.Errorf("bodies = %q", bodies)
	}
	e.expect(fmt.Sprintf("gh issue comment %d -b 'on the PR'", pull.Number), fmt.Sprintf("~https://github.com/octo/hello/pull/%d#issuecomment-", pull.Number), "", 0)

	before := e.server.Count("POST", "/repos/{owner}/{repo}/issues/{number}/comments")
	e.expect("gh issue comment 1", "", "~flags required when not running interactively\n\nUsage:  gh issue comment {<number> | <url>} [flags]\n\nFlags:\n  -b, --body text        The comment body text\n", 1)
	e.expect("gh issue comment 1 -b a -F x", "", "~specify only one of `--body`, `--body-file`, `--editor`, or `--web`", 1)
	e.expect("gh issue comment 1 --edit-last -b x", "", "--edit-last is not supported in AgentFS; add a new comment instead\n", 1)
	e.expect("gh issue comment 1 --delete-last", "", "~should provide `--yes` to confirm deletion in non-interactive mode", 1)
	e.expect("gh issue comment 1 --delete-last --yes", "", "--delete-last is not supported in AgentFS\n", 1)
	e.expect("gh issue comment 1 --delete-last -b x", "", "~should not provide comment body when using `--delete-last`", 1)
	e.expect("gh issue comment 1 --yes -b x", "", "~`--yes` should only be used with `--delete-last`", 1)
	e.expect("gh issue comment 1 --create-if-none -b x", "", "~`--create-if-none` can only be used with `--edit-last`", 1)
	e.expect("gh issue comment 1 --attach x.png", "", "--attach is not supported in AgentFS\n", 1)
	e.expect("gh issue comment 1 -b x --web", "", "~--web is not supported", 1)
	e.expect("gh issue comment 1 -e", "", "~--editor is not supported", 1)
	e.expect("gh issue comment 99 -b x", "", "GraphQL: Could not resolve to an issue or pull request with the number of 99. (repository.issue)\n", 1)
	e.expect("gh issue comment x -b x", "", "invalid issue format: \"x\"\n", 1)
	if after := e.server.Count("POST", "/repos/{owner}/{repo}/issues/{number}/comments"); after != before {
		t.Errorf("refused comments posted %d", after-before)
	}

	// A retry recognizes the comment whose response was lost.
	e.server.Tick()
	prepared := e.server.Now()
	e.withInvocation("c1", prepared, false)
	e.server.DropResponse("POST", "/repos/octo/hello/issues/3/comments")
	if _, _, code := e.run("gh issue comment 3 -b 'retry me'"); code == 0 {
		t.Fatal("dropped response succeeded")
	}
	e.withInvocation("c1", prepared, true)
	e.expect("gh issue comment 3 -b 'retry me'", commentURL(3)+"\n", "", 0)
	if n := e.server.Count("POST", "/repos/octo/hello/issues/3/comments"); n != 1 {
		t.Errorf("retry posted again: %d posts", n)
	}
}

func TestIssueCloseAndReopen(t *testing.T) {
	e := newTestEnv(t)
	seedIssues(e)
	e.expect("gh issue close 1", "", "gh issue close is not allowed: the host has not enabled it for this session\n", 1)
	e.expect("gh issue reopen 3", "", "gh issue reopen is not allowed: the host has not enabled it for this session\n", 1)
	if n := len(e.server.Writes()); n != 0 {
		t.Fatalf("gated commands wrote %d times", n)
	}

	e = newTestEnv(t, func(c *Config) { c.Enable = []string{"issue close", "issue reopen"} })
	_, _, _, pull := seedIssues(e)
	issue := func(n int) fakegithub.Issue {
		e.server.Lock()
		defer e.server.Unlock()
		return *e.repo.Issues[n]
	}
	e.expect("gh issue close 1", "", "✓ Closed issue octo/hello#1 (First  issue\n)\n", 0)
	if got := issue(1); got.State != "CLOSED" || got.StateReason != "COMPLETED" || got.ClosedAt == nil {
		t.Errorf("closed issue = %+v", got)
	}
	e.expect("gh issue close 1", "", "! Issue octo/hello#1 (First  issue\n) is already closed\n", 0)
	e.expect("gh issue reopen 1", "", "✓ Reopened issue octo/hello#1 (First  issue\n)\n", 0)
	e.expect("gh issue reopen 1", "", "! Issue octo/hello#1 (First  issue\n) is already open\n", 0)

	e.server.ResetRequests()
	e.expect("gh issue close 2 --reason 'not planned' --comment 'Closing this issue'", "", "✓ Closed issue octo/hello#2 (Second)\n", 0)
	var writes []string
	for _, w := range e.server.Writes() {
		writes = append(writes, w.Method+" "+w.Path+" "+w.Operation)
	}
	if !slices.Equal(writes, []string{"POST /repos/octo/hello/issues/2/comments ", "POST /graphql IssueClose"}) {
		t.Errorf("writes = %q", writes)
	}
	if got := issue(2); got.StateReason != "NOT_PLANNED" {
		t.Errorf("reason = %q", got.StateReason)
	}
	e.expect("gh issue reopen 2 -c 'Back again'", "", "✓ Reopened issue octo/hello#2 (Second)\n", 0)
	e.expect("gh issue close 2 --duplicate-of 1", "", "✓ Closed issue octo/hello#2 (Second)\n", 0)
	if got := issue(2); got.StateReason != "DUPLICATE" || got.DuplicateOf != fmt.Sprintf("I_%d_1", e.repo.ID) {
		t.Errorf("duplicate = %+v", got)
	}
	e.expect("gh issue reopen 2", "", "~Reopened", 0)
	e.expect("gh issue close 2 --duplicate-of https://github.com/octo/hello/issues/1 -r duplicate", "", "✓ Closed issue octo/hello#2 (Second)\n", 0)
	e.expect("gh issue reopen 2", "", "~Reopened", 0)

	e.server.ResetRequests()
	e.expect("gh issue close 2 --duplicate-of 1 --reason completed", "", "~`--duplicate-of` can only be used with `--reason duplicate`", 1)
	e.expect("gh issue close 2 --duplicate-of 2", "", "~`--duplicate-of` cannot reference the current issue", 1)
	e.expect(fmt.Sprintf("gh issue close 2 --duplicate-of %d", pull.Number), "", "~`--duplicate-of` must reference an issue", 1)
	e.expect("gh issue close 2 --duplicate-of x", "", "~invalid value for `--duplicate-of`: invalid issue format: \"x\"", 1)
	e.expect("gh issue close 2 --duplicate-of https://github.com/evil/repo/issues/1", "", "~is not authorized", 1)
	e.expect("gh issue close 2 -r wontfix", "", "~valid values are {completed|not planned|duplicate}", 1)
	e.expect("gh issue close 99", "", "~Could not resolve to an issue or pull request with the number of 99", 1)
	e.expect("gh issue close", "", "~accepts 1 arg(s), received 0", 1)
	if n := len(e.server.Writes()); n != 0 {
		t.Errorf("refused closes wrote %d times", n)
	}

	// A pull request number also needs the host to allow pr close.
	e.expect(fmt.Sprintf("gh issue close %d", pull.Number), "", "gh pr close is not allowed: the host has not enabled it for this session\n", 1)
	e.expect(fmt.Sprintf("gh issue close %d --duplicate-of 1", pull.Number), "", "gh pr close is not allowed: the host has not enabled it for this session\n", 1)
	e.expect(fmt.Sprintf("gh issue reopen %d", pull.Number), "", "gh pr reopen is not allowed: the host has not enabled it for this session\n", 1)
	if n := len(e.server.Writes()); n != 0 {
		t.Errorf("pull request close wrote %d times", n)
	}
	e = newTestEnv(t, func(c *Config) { c.Enable = []string{"issue close", "issue reopen", "pr close", "pr reopen"} })
	_, _, _, pull = seedIssues(e)
	e.expect(fmt.Sprintf("gh issue close %d --duplicate-of 1", pull.Number), "", "~`--duplicate-of` is only supported for issues", 1)
	e.expect(fmt.Sprintf("gh issue close %d", pull.Number), "", fmt.Sprintf("✓ Closed issue octo/hello#%d (A pull request)\n", pull.Number), 0)
	e.expect(fmt.Sprintf("gh issue reopen %d", pull.Number), "", fmt.Sprintf("✓ Reopened issue octo/hello#%d (A pull request)\n", pull.Number), 0)
	if n := e.server.Count("PATCH", "/repos/octo/hello/issues/{number}"); n != 2 {
		t.Errorf("pull request state changes = %d", n)
	}

	ro := newTestEnv(t, func(c *Config) { c.ReadOnly, c.Enable = true, []string{"issue close"} })
	ro.expect("gh issue close 1", "", "gh issue close is not allowed: the host has made GitHub read-only for this session\n", 1)
}

func TestIssueCloseRetry(t *testing.T) {
	e := newTestEnv(t, func(c *Config) { c.Enable = []string{"issue close", "issue reopen"} })
	seedIssues(e)
	e.server.SetNow(e.server.Now().Add(time.Hour))
	prepared := e.server.Now()

	// The closing comment's response is lost, so the first attempt fails
	// before closing. The retry finds the comment and closes.
	e.withInvocation("x1", prepared, false)
	e.server.DropResponse("POST", "/repos/octo/hello/issues/1/comments")
	if _, _, code := e.run("gh issue close 1 -c Done"); code == 0 {
		t.Fatal("dropped comment succeeded")
	}
	e.withInvocation("x1", prepared, true)
	e.expect("gh issue close 1 -c Done", "", "✓ Closed issue octo/hello#1 (First  issue\n)\n", 0)
	if n := e.server.Count("POST", "/repos/octo/hello/issues/1/comments"); n != 1 {
		t.Errorf("comments posted = %d", n)
	}
	// Retrying after the close succeeded reports success without writing.
	e.server.ResetRequests()
	e.withInvocation("x1", prepared, true)
	e.expect("gh issue close 1 -c Done", "", "✓ Closed issue octo/hello#1 (First  issue\n)\n", 0)
	if n := len(e.server.Writes()); n != 0 {
		t.Errorf("retry after close wrote %d times", n)
	}
	// A new invocation reports the issue as already closed.
	e.withInvocation("x2", e.server.Now().Add(time.Hour), false)
	e.expect("gh issue close 1", "", "! Issue octo/hello#1 (First  issue\n) is already closed\n", 0)
	// Reopen retries the same way.
	reopened := e.server.Now()
	e.withInvocation("x3", reopened, false)
	e.expect("gh issue reopen 1", "", "~Reopened", 0)
	e.withInvocation("x3", reopened, true)
	e.expect("gh issue reopen 1", "", "✓ Reopened issue octo/hello#1 (First  issue\n)\n", 0)
}
