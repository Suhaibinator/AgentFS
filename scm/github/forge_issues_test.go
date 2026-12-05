package github_test

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/github"
)

var (
	_ scm.IssueTracker     = (*github.Provider)(nil)
	_ scm.RepositoryViewer = (*github.Provider)(nil)
)

func TestIssueSearchQuery(t *testing.T) {
	for _, tc := range []struct {
		opts scm.IssueListOptions
		want string
	}{
		{scm.IssueListOptions{State: "open"}, "repo:o/r state:open type:issue"},
		{scm.IssueListOptions{State: "all", Labels: []string{"help wanted", "bug"}, Milestone: "The big 1.0", Assignee: "a", Author: "app/dependabot", Mention: "m"},
			`assignee:a author:app/dependabot label:"help wanted" label:bug mentions:m milestone:"The big 1.0" repo:o/r type:issue`},
		{scm.IssueListOptions{State: "open", Search: "crash is:closed"}, "( crash is:closed ) repo:o/r type:issue"},
		{scm.IssueListOptions{State: "closed", Search: `"exact phrase" (a OR b)`}, `( "exact phrase" (a OR b) ) repo:o/r state:closed type:issue`},
		// Values that are not plain words are quoted, so they add no syntax.
		{scm.IssueListOptions{Labels: []string{"bug)OR(repo:evil/x"}}, `label:"bug)OR(repo:evil/x" repo:o/r type:issue`},
		{scm.IssueListOptions{Labels: []string{"日本"}}, `label:"日本" repo:o/r type:issue`},
	} {
		got, err := github.IssueSearchQuery("o/r", tc.opts)
		if err != nil || got != tc.want {
			t.Errorf("IssueSearchQuery(%+v) = %q, %v\n  want %q", tc.opts, got, err, tc.want)
		}
	}
	for _, opts := range []scm.IssueListOptions{
		{Search: "x ) OR ( y"}, {Search: "( x"}, {Search: `"x`}, {Search: `\"x`},
		{Labels: []string{`a" OR "b`}}, {Assignee: "a\nb"}, {Milestone: `"`},
	} {
		if got, err := github.IssueSearchQuery("o/r", opts); err == nil {
			t.Errorf("IssueSearchQuery(%+v) = %q, want an error", opts, got)
		}
	}
}

func TestIssueTrackerAgainstFake(t *testing.T) {
	server, provider := fakeForge(t)
	repo := server.AddRepo("octo", "hello")
	server.AddUser("hubot", "")
	server.AddLabel(repo, "Bug", "", "d73a4a")
	server.AddMilestone(repo, "v1")
	ctx := context.Background()

	created, err := provider.CreateIssue(ctx, "octo/hello", scm.IssueCreate{
		Title: "T", Body: "B", Labels: []string{"bug"}, Assignees: []string{"hubot"}, Milestone: "V1",
	})
	if err != nil || created.Number != 1 || created.URL != "https://github.com/octo/hello/issues/1" {
		t.Fatalf("CreateIssue = %+v, %v", created, err)
	}
	if got := repo.Issues[1]; got.Labels[0] != "Bug" || got.Assignees[0] != "hubot" || got.Milestone != "v1" || got.Author != "monalisa" {
		t.Errorf("created = %+v", got)
	}
	for in, want := range map[string]scm.IssueCreate{
		"could not add label: 'x' not found":            {Title: "T", Labels: []string{"x"}},
		"could not assign user: 'x' not found":          {Title: "T", Assignees: []string{"x"}},
		"could not add to milestone 'x': 'x' not found": {Title: "T", Milestone: "x"},
	} {
		if _, err := provider.CreateIssue(ctx, "octo/hello", want); err == nil || err.Error() != in {
			t.Errorf("CreateIssue(%+v) error = %v, want %q", want, err, in)
		}
	}

	issue, err := provider.Issue(ctx, "octo/hello", 1, []string{"id", "title", "labels", "assignees", "milestone", "comments"})
	if err != nil || issue.ID == "" || issue.Title != "T" || len(issue.Labels) != 1 || issue.Assignees[0].Login != "hubot" ||
		issue.Milestone.Title != "v1" || issue.Comments == nil || issue.IsPullRequest {
		t.Fatalf("Issue = %+v, %v", issue, err)
	}
	pull := server.AddPull(repo, "feature", "PR", "")
	if got, err := provider.Issue(ctx, "octo/hello", pull.Number, []string{"id", "state"}); err != nil || !got.IsPullRequest || got.State != "OPEN" {
		t.Errorf("Issue(pull) = %+v, %v", got, err)
	}
	if _, err := provider.Issue(ctx, "octo/hello", 99, []string{"id"}); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Issue(99) error = %v", err)
	}

	if err := provider.SetIssueState(ctx, "octo/hello", 1, scm.IssueStateChange{State: "CLOSED", Reason: "not planned"}); err != nil {
		t.Fatal(err)
	}
	if got := repo.Issues[1]; got.State != "CLOSED" || got.StateReason != "NOT_PLANNED" {
		t.Errorf("closed = %+v", got)
	}
	if err := provider.SetIssueState(ctx, "octo/hello", 1, scm.IssueStateChange{State: "OPEN"}); err != nil || repo.Issues[1].State != "OPEN" {
		t.Errorf("reopen: %v %+v", err, repo.Issues[1])
	}
	if err := provider.SetIssueState(ctx, "octo/hello", pull.Number, scm.IssueStateChange{State: "CLOSED", PullRequest: true}); err != nil || repo.Pulls[pull.Number].State != "CLOSED" {
		t.Errorf("close pull: %v %+v", err, repo.Pulls[pull.Number])
	}

	// Listing pages through results and stops at Since.
	for i := 0; i < 120; i++ {
		server.AddIssue(repo, "bulk", "")
	}
	list, err := provider.ListIssues(ctx, "octo/hello", scm.IssueListOptions{State: "all", Limit: 150})
	if err != nil || len(list.Issues) != 121 || list.Issues[0].Number != 122 || list.Issues[120].Number != 1 {
		t.Fatalf("ListIssues = %d issues, %v", len(list.Issues), err)
	}
	since := repo.Issues[100].CreatedAt
	list, err = provider.ListIssues(ctx, "octo/hello", scm.IssueListOptions{State: "all", Limit: 150, Since: since})
	if err != nil || len(list.Issues) != 23 {
		t.Errorf("ListIssues(since) = %d issues, %v", len(list.Issues), err)
	}
	list, err = provider.ListIssues(ctx, "octo/hello", scm.IssueListOptions{State: "all", Limit: 5, Labels: []string{"bug"}})
	if err != nil || len(list.Issues) != 1 || list.Issues[0].Number != 1 {
		t.Errorf("ListIssues(label) = %+v, %v", list, err)
	}
	if _, err := provider.ListIssues(ctx, "octo/hello", scm.IssueListOptions{Limit: 5, Search: "x ) OR ( repo:evil/x"}); err == nil {
		t.Error("an ungrouped search was sent")
	}

	server.IssueSettings(repo).Disabled = true
	if _, err := provider.ListIssues(ctx, "octo/hello", scm.IssueListOptions{Limit: 5}); err == nil || err.Error() != "the 'octo/hello' repository has disabled issues" {
		t.Errorf("disabled list error = %v", err)
	}
	if _, err := provider.CreateIssue(ctx, "octo/hello", scm.IssueCreate{Title: "T"}); err == nil || err.Error() != "the 'octo/hello' repository has disabled issues" {
		t.Errorf("disabled create error = %v", err)
	}
}

func TestRepositoryViewAgainstFake(t *testing.T) {
	server, provider := fakeForge(t)
	repo := server.AddRepo("octo", "hello")
	repo.Description = "demo"
	server.SetReadme(repo, "", "README.md", "# Hi\n")
	ctx := context.Background()

	info, err := provider.RepositoryView(ctx, "octo/hello", []string{"name", "description", "repositoryTopics", "languages", "defaultBranchRef"})
	if err != nil || info.Name != "hello" || info.Description != "demo" || info.Languages == nil || info.DefaultBranchRef.Name != "main" {
		t.Fatalf("RepositoryView = %+v, %v", info, err)
	}
	if !strings.Contains(server.Requests()[len(server.Requests())-1].Body, "repositoryTopics(first:100)") {
		t.Errorf("query = %s", server.Requests()[len(server.Requests())-1].Body)
	}
	if _, err := provider.RepositoryView(ctx, "octo/missing", nil); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing repository error = %v", err)
	}
	readme, err := provider.Readme(ctx, "octo/hello", "")
	if err != nil || readme.Content != "# Hi\n" || readme.Filename != "README.md" {
		t.Errorf("Readme = %+v, %v", readme, err)
	}
	if _, err := provider.Readme(ctx, "octo/hello", "other"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Readme(other) error = %v", err)
	}
}
