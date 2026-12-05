package github_test

// Owner: G1 (pr-read). The pull request reader against the fake.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/internal/fakegithub"
	"github.com/Suhaibinator/AgentFS/scm"
)

func TestPullRequestReaderList(t *testing.T) {
	server, provider := fakeForge(t)
	repo := server.AddRepo("octo", "hello")
	for i := 0; i < 150; i++ {
		server.AddPull(repo, fmt.Sprintf("b%d", i), fmt.Sprintf("Change %d", i), "")
	}
	ctx := context.Background()
	list, err := provider.ListPullRequests(ctx, "octo/hello", scm.PullRequestListOptions{State: "open", Limit: 120, Fields: []string{"number", "title"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.PullRequests) != 120 || list.PullRequests[0].Number != 150 || list.PullRequests[119].Number != 31 || list.TotalCount != 150 {
		t.Fatalf("list = %d items, first %d, total %d", len(list.PullRequests), list.PullRequests[0].Number, list.TotalCount)
	}
	ops := server.Operations()
	if len(ops) != 2 || ops[0] != "PullRequestList" {
		t.Errorf("operations = %q, want two PullRequestList pages", ops)
	}
	for _, r := range server.Requests() {
		if limit := r.Variables["limit"]; limit != float64(100) && limit != float64(20) {
			t.Errorf("page size %v", limit)
		}
	}

	if _, err := provider.ListPullRequests(ctx, "octo/hello", scm.PullRequestListOptions{Limit: 1, Fields: []string{"nope"}}); err == nil ||
		!strings.Contains(err.Error(), "nope") {
		t.Errorf("unknown field error = %v", err)
	}
	if _, err := provider.ListPullRequests(ctx, "octo/missing", scm.PullRequestListOptions{Limit: 1, Fields: []string{"number"}}); err == nil {
		t.Error("missing repository listed")
	}
}

func TestPullRequestReaderSearchScope(t *testing.T) {
	server, provider := fakeForge(t)
	repo := server.AddRepo("octo", "hello")
	server.AddPull(repo, "feature", "Feature", "")
	ctx := context.Background()
	opts := func(search string) scm.PullRequestListOptions {
		return scm.PullRequestListOptions{State: "open", Search: search, Limit: 30, Fields: []string{"number"}}
	}
	for _, tc := range []struct {
		opts  scm.PullRequestListOptions
		query string
	}{
		{opts("fix"), "fix repo:octo/hello state:open type:pr"},
		{opts("a OR b"), "( a OR b ) repo:octo/hello state:open type:pr"},
		{opts("(a) b"), "( (a) b ) repo:octo/hello state:open type:pr"},
		{opts(`"exact phrase" fix`), `"exact phrase" fix repo:octo/hello state:open type:pr`},
		{scm.PullRequestListOptions{State: "merged", Labels: []string{"z", "needs tests"}, Author: "app/dependabot", Limit: 5, Fields: []string{"number"}},
			`author:app/dependabot is:merged label:"needs tests" label:z repo:octo/hello type:pr`},
	} {
		before := len(server.SearchQueries())
		if _, err := provider.ListPullRequests(ctx, "octo/hello", tc.opts); err != nil {
			t.Fatalf("%+v: %v", tc.opts, err)
		}
		if got := server.SearchQueries()[before:]; len(got) != 1 || got[0] != tc.query {
			t.Errorf("%+v: query %q, want %q", tc.opts, got, tc.query)
		}
	}
	for _, bad := range []scm.PullRequestListOptions{
		opts("a) OR (repo:evil/x"), opts("(a"), opts("a)"),
		// An open quote would swallow the repo: qualifier that follows.
		opts(`"fix`), opts(`"a" "b`), opts(`fix \" x`),
		{Author: `x" repo:evil/x "`, Limit: 1, Fields: []string{"number"}},
		{Labels: []string{`a\`}, Limit: 1, Fields: []string{"number"}},
		{Assignee: "x\ny", Limit: 1, Fields: []string{"number"}},
	} {
		before := len(server.Requests())
		if _, err := provider.ListPullRequests(ctx, "octo/hello", bad); err == nil {
			t.Errorf("%+v: accepted", bad)
		}
		if len(server.Requests()) != before {
			t.Errorf("%+v: sent a request", bad)
		}
	}

	// Results from other repositories are dropped even if the host
	// returns them.
	server.SetGraphQLFixture("PullRequestSearch", []byte(`{"data":{"search":{"issueCount":2,"nodes":[
		{"number":7,"searchRepository":{"nameWithOwner":"evil/x"}},
		{"number":1,"searchRepository":{"nameWithOwner":"Octo/Hello"}}],
		"pageInfo":{"hasNextPage":false,"endCursor":"2"}}}}`))
	list, err := provider.ListPullRequests(ctx, "octo/hello", opts("x"))
	if err != nil || len(list.PullRequests) != 1 || list.PullRequests[0].Number != 1 {
		t.Fatalf("filtered search = %+v, %v", list, err)
	}

	// Searches beyond 1000 results report the cap.
	list, err = provider.ListPullRequests(ctx, "octo/hello", scm.PullRequestListOptions{Search: "x", Limit: 1001, Fields: []string{"number"}})
	if err != nil || !list.SearchCapped {
		t.Errorf("capped search = %+v, %v", list, err)
	}
}

func TestPullRequestReaderView(t *testing.T) {
	server, provider := fakeForge(t)
	repo := server.AddRepo("octo", "hello")
	pr := server.AddPull(repo, "feature", "Feature", "Body")
	for i := 0; i < 130; i++ {
		server.AddComment(repo, pr.Number, "hubot", fmt.Sprintf("comment %d", i))
		server.AddReview(repo, pr.Number, "hubot", "COMMENTED", fmt.Sprintf("review %d", i))
	}
	ctx := context.Background()
	got, err := provider.PullRequest(ctx, "octo/hello", pr.Number, []string{"number", "title", "comments", "reviews", "author"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "Feature" || got.Author.Login != "monalisa" || len(got.Comments) != 130 || len(got.Reviews) != 130 ||
		got.Comments[129].Body != "comment 129" || got.Reviews[100].Body != "review 100" {
		t.Fatalf("pull request = %q by %q, %d comments, %d reviews", got.Title, got.Author.Login, len(got.Comments), len(got.Reviews))
	}
	ops := strings.Join(server.Operations(), ",")
	if ops != "PullRequestByNumber,CommentsForPullRequest,ReviewsForPullRequest" {
		t.Errorf("operations = %s", ops)
	}

	_, err = provider.PullRequest(ctx, "octo/hello", 99, []string{"number"})
	if !errors.Is(err, fs.ErrNotExist) || err.Error() != "GraphQL: Could not resolve to a PullRequest with the number of 99. (repository.pullRequest)" {
		t.Errorf("missing pull request error = %v", err)
	}
	if _, err := provider.PullRequest(ctx, "octo/hello", 0, []string{"number"}); err == nil {
		t.Error("number 0 accepted")
	}
}

func TestPullRequestReaderForBranch(t *testing.T) {
	server, provider := fakeForge(t)
	repo := server.AddRepo("octo", "hello")
	old := server.AddPull(repo, "feature", "Old", "")
	old.State = "CLOSED"
	server.AddPull(repo, "feature", "Current", "")
	merged := server.AddPull(repo, "main", "On main", "")
	merged.State = "MERGED"
	ctx := context.Background()
	got, err := provider.PullRequestForBranch(ctx, "octo/hello", scm.PullRequestBranchOptions{HeadBranch: "feature", Fields: []string{"title"}})
	if err != nil || got.Title != "Current" {
		t.Fatalf("for branch = %+v, %v", got, err)
	}
	// A closed pull request from the default branch does not count.
	if _, err := provider.PullRequestForBranch(ctx, "octo/hello", scm.PullRequestBranchOptions{HeadBranch: "main"}); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("default branch = %v", err)
	}
	if _, err := provider.PullRequestForBranch(ctx, "octo/hello", scm.PullRequestBranchOptions{HeadBranch: "nothing"}); err == nil ||
		err.Error() != `no pull requests found for branch "nothing"` {
		t.Errorf("no pull request = %v", err)
	}
}

func TestPullRequestReaderDiffAndFiles(t *testing.T) {
	server, provider := fakeForge(t)
	repo := server.AddRepo("octo", "hello")
	pr := server.AddPull(repo, "feature", "Feature", "")
	pr.Diff, pr.Patch = "diff --git a/x b/x\n+1\n", "From abc\n"
	for i := 0; i < 120; i++ {
		pr.Files = append(pr.Files, fakegithub.PullFile{Path: fmt.Sprintf("f%03d", i), Additions: i, Status: "added"})
	}
	ctx := context.Background()
	diff, err := provider.PullRequestDiff(ctx, "octo/hello", pr.Number, scm.PullRequestDiffOptions{})
	if err != nil || string(diff) != pr.Diff {
		t.Fatalf("diff = %q, %v", diff, err)
	}
	requests := server.Requests()
	if accept := requests[len(requests)-1].Header.Get("Accept"); accept != "application/vnd.github.v3.diff" {
		t.Errorf("diff Accept = %q", accept)
	}
	patch, err := provider.PullRequestDiff(ctx, "octo/hello", pr.Number, scm.PullRequestDiffOptions{Patch: true, MaxBytes: 4})
	if err != nil || string(patch) != "From" {
		t.Errorf("patch = %q, %v", patch, err)
	}
	if _, err := provider.PullRequestDiff(ctx, "octo/hello", 99, scm.PullRequestDiffOptions{}); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing diff = %v", err)
	}
	files, err := provider.PullRequestFiles(ctx, "octo/hello", pr.Number)
	if err != nil || len(files) != 120 || files[119].Path != "f119" || files[5].Additions != 5 {
		t.Fatalf("files = %d, %v", len(files), err)
	}
}

func TestPullRequestReaderChecks(t *testing.T) {
	server, provider := fakeForge(t)
	repo := server.AddRepo("octo", "hello")
	pr := server.AddPull(repo, "feature", "Feature", "")
	server.AddCheck(repo, pr.HeadSHA, fakegithub.Check{Name: "build", Workflow: "CI", Event: "push", Status: "COMPLETED", Conclusion: "SUCCESS", Required: true})
	server.AddCheck(repo, pr.HeadSHA, fakegithub.Check{Kind: "StatusContext", Name: "deploy", State: "PENDING", Description: "Waiting"})
	ctx := context.Background()
	checks, err := provider.PullRequestChecks(ctx, "octo/hello", pr.Number, scm.PullRequestChecksOptions{})
	if err != nil || len(checks) != 2 {
		t.Fatalf("checks = %+v, %v", checks, err)
	}
	if c := checks[0]; c.Kind != "CheckRun" || c.Name != "build" || c.Workflow != "CI" || c.Event != "push" || !c.IsRequired || c.Conclusion != "SUCCESS" {
		t.Errorf("check run = %+v", c)
	}
	if c := checks[1]; c.Kind != "StatusContext" || c.Name != "deploy" || c.State != "PENDING" || c.Description != "Waiting" || c.IsRequired {
		t.Errorf("status = %+v", c)
	}
	required, err := provider.PullRequestChecks(ctx, "octo/hello", pr.Number, scm.PullRequestChecksOptions{RequiredOnly: true})
	if err != nil || len(required) != 1 {
		t.Errorf("required = %+v, %v", required, err)
	}
	pr.HeadSHA = ""
	if _, err := provider.PullRequestChecks(ctx, "octo/hello", pr.Number, scm.PullRequestChecksOptions{}); !errors.Is(err, scm.ErrNoCommit) {
		t.Errorf("no commit = %v", err)
	}
	if _, err := provider.PullRequestChecks(ctx, "octo/hello", 99, scm.PullRequestChecksOptions{}); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing = %v", err)
	}
}

func TestPullRequestReaderStatus(t *testing.T) {
	server, provider := fakeForge(t)
	repo := server.AddRepo("octo", "hello")
	mine := server.AddPull(repo, "feature", "Mine", "")
	theirs := server.AddPull(repo, "fix", "Theirs", "")
	theirs.Author, theirs.ReviewRequests = "hubot", []string{"monalisa"}
	other := server.AddRepo("evil", "x")
	server.AddPull(other, "leak", "Leak", "").ReviewRequests = []string{"monalisa"}
	ctx := context.Background()
	status, err := provider.PullRequestStatus(ctx, "octo/hello", scm.PullRequestStatusOptions{CurrentBranch: "feature"})
	if err != nil {
		t.Fatal(err)
	}
	if status.CurrentPR == nil || status.CurrentPR.Number != mine.Number || len(status.CreatedByViewer) != 1 ||
		len(status.ReviewRequested) != 1 || status.ReviewRequested[0].Number != theirs.Number || status.DefaultBranch != "main" ||
		status.CreatedByViewerCount != 1 || status.ReviewRequestedCount != 1 {
		t.Fatalf("status = %+v", status)
	}
	queries := server.SearchQueries()
	if len(queries) != 2 || queries[0] != "repo:octo/hello state:open is:pr author:@me" || queries[1] != "repo:octo/hello state:open review-requested:@me" {
		t.Errorf("queries = %q", queries)
	}
	if _, err := provider.PullRequestStatus(ctx, "octo/hello", scm.PullRequestStatusOptions{Fields: []string{"nope"}}); err == nil {
		t.Error("unknown field accepted")
	}
}

func TestPullRequestReaderStatusEnterprise(t *testing.T) {
	server, provider := fakeForge(t, fakegithub.WithEnterprise("ghe.example.com"))
	repo := server.AddRepo("octo", "hello")
	server.AddPull(repo, "feature", "Mine", "")
	if _, err := provider.PullRequestStatus(context.Background(), "octo/hello", scm.PullRequestStatusOptions{}); err != nil {
		t.Fatal(err)
	}
	queries := server.SearchQueries()
	if len(queries) != 2 || !strings.HasSuffix(queries[0], "author:monalisa") || !strings.HasSuffix(queries[1], "review-requested:monalisa") {
		t.Errorf("enterprise queries = %q", queries)
	}
}

// A token without access to Projects fails any query that selects
// projectItems. Like gh, the reader retries without projects instead of
// failing pr view (seen live with a classic token lacking read:project).
func TestPullRequestReaderIgnoresProjectScopeErrors(t *testing.T) {
	server, provider := fakeForge(t)
	repo := server.AddRepo("octo", "hello")
	pr := server.AddPull(repo, "feature", "Feature", "Body")
	ctx := context.Background()
	const scopeError = `{"data":null,"errors":[{"type":"INSUFFICIENT_SCOPES","message":"Your token has not been granted the required scopes to execute this query. The 'id' field requires one of the following scopes: ['read:project'], but your token has only been granted the: ['repo'] scopes."}]}`

	server.FailNext("POST", "/graphql", 200, scopeError)
	got, err := provider.PullRequest(ctx, "octo/hello", pr.Number, []string{"number", "title", "projectItems"})
	if err != nil || got.Title != "Feature" || len(got.ProjectItems) != 0 {
		t.Fatalf("view with projects unavailable = %+v, %v", got, err)
	}
	server.FailNext("POST", "/graphql", 200, scopeError)
	if _, err := provider.PullRequestForBranch(ctx, "octo/hello", scm.PullRequestBranchOptions{HeadBranch: "feature", Fields: []string{"number", "projectItems"}}); err != nil {
		t.Fatalf("branch lookup with projects unavailable: %v", err)
	}
	server.FailNext("POST", "/graphql", 200, scopeError)
	if list, err := provider.ListPullRequests(ctx, "octo/hello", scm.PullRequestListOptions{State: "open", Limit: 5, Fields: []string{"number", "projectItems"}}); err != nil || len(list.PullRequests) != 1 {
		t.Fatalf("list with projects unavailable = %v, %v", list, err)
	}
	// Without projectItems the same error is not retried.
	server.FailNext("POST", "/graphql", 200, scopeError)
	if _, err := provider.PullRequest(ctx, "octo/hello", pr.Number, []string{"number"}); err == nil || !strings.Contains(err.Error(), "read:project") {
		t.Fatalf("unrelated scope error = %v", err)
	}
}
