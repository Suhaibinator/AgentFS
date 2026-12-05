package github_test

// Owner: G2 (pr-write). The GitHub provider's PullRequestWriter against the
// fake.

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/internal/fakegithub"
	"github.com/Suhaibinator/AgentFS/scm"
)

func TestPullRequestWriterAgainstFake(t *testing.T) {
	server, provider := fakeForge(t)
	repo := server.AddRepo("octo", "hello")
	repo.Branches["feature"] = strings.Repeat("b", 40)
	server.DefineLabel(repo, "bug", "d73a4a", "")
	server.DefineMilestone(repo, "v1")
	server.AddUser("hubot", "Hubot")
	server.DefineTeam("octo", "core", "Core")
	ctx := context.Background()
	var w scm.PullRequestWriter = provider

	in := scm.PullRequestCreate{
		Title: "T", Body: "B", Base: "main", Head: "feature", Draft: true, MaintainerCanModify: true,
		Labels: []string{"BUG"}, Assignees: []string{"monalisa"}, Reviewers: []string{"hubot", "octo/core"}, Milestone: "v1",
	}
	pr, err := w.CreatePullRequest(ctx, "octo/hello", in)
	if err != nil {
		t.Fatal(err)
	}
	if pr.Number != 1 || pr.URL != "https://github.com/octo/hello/pull/1" || pr.State != "OPEN" || !pr.IsDraft ||
		pr.HeadRefName != "feature" || pr.BaseRefName != "main" || pr.Author.Login != "monalisa" || pr.ID == "" {
		t.Errorf("created %+v", pr)
	}
	got, err := w.PullRequestTarget(ctx, "octo/hello", 1)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Labels, []string{"bug"}) || !slices.Equal(got.Assignees, []string{"monalisa"}) ||
		!slices.Equal(got.ReviewRequests, []string{"hubot", "octo/core"}) || got.Milestone != "v1" || got.HeadLabel() != "feature" {
		t.Errorf("target %+v", got)
	}

	if _, err := w.CreatePullRequest(ctx, "octo/hello", in); !errors.Is(err, scm.ErrAlreadyExists) {
		t.Errorf("duplicate create: %v", err)
	}
	server.ResetRequests()
	for _, bad := range []scm.PullRequestCreate{
		{Title: "T", Base: "main", Head: "feature", Labels: []string{"nope"}},
		{Title: "T", Base: "main", Head: "feature", Milestone: "v9"},
	} {
		if _, err := w.CreatePullRequest(ctx, "octo/hello", bad); !errors.Is(err, scm.ErrUnknownMetadata) {
			t.Errorf("unknown metadata: %v", err)
		}
	}
	for _, r := range server.Requests() {
		if r.Operation == "PullRequestCreate" {
			t.Errorf("created despite unknown metadata")
		}
	}

	list, err := w.PullRequestTargetsForHead(ctx, "octo/hello", "feature", []string{"OPEN"})
	if err != nil || len(list.PullRequests) != 1 || list.DefaultBranch != "main" {
		t.Errorf("for head: %+v, %v", list, err)
	}
	if _, err := w.PullRequestTarget(ctx, "octo/hello", 9); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing: %v", err)
	}

	title, base := "New", "main"
	if err := w.EditPullRequest(ctx, "octo/hello", pr.Ref(), scm.PullRequestEdit{
		Title: &title, Base: &base, RemoveLabels: []string{"bug"}, RemoveReviewers: []string{"octo/core"}, AddAssignees: []string{"hubot"},
	}); err != nil {
		t.Fatal(err)
	}
	got, _ = w.PullRequestTarget(ctx, "octo/hello", 1)
	if got.Title != "New" || len(got.Labels) != 0 || !slices.Equal(got.ReviewRequests, []string{"hubot"}) ||
		!slices.Equal(got.Assignees, []string{"monalisa", "hubot"}) {
		t.Errorf("edited %+v", got)
	}

	if err := w.SetPullRequestDraft(ctx, "octo/hello", scm.PullRequestRef{Number: 1}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := w.CreatePullRequestReview(ctx, "octo/hello", pr.Ref(), scm.ReviewCreate{Event: "COMMENT", Body: "hm"}); err != nil {
		t.Fatal(err)
	}
	reviews, err := w.ListPullRequestReviews(ctx, "octo/hello", pr.Ref())
	if err != nil || len(reviews) != 1 || reviews[0].State != "COMMENTED" || reviews[0].Author != "monalisa" || reviews[0].Body != "hm" {
		t.Errorf("reviews %+v, %v", reviews, err)
	}

	if _, err := w.MergePullRequest(ctx, "octo/hello", pr.Ref(), scm.PullRequestMerge{Method: "squash", Subject: "S"}); err != nil {
		t.Fatal(err)
	}
	got, _ = w.PullRequestTarget(ctx, "octo/hello", 1)
	if got.State != "MERGED" || got.MergedAt == nil || got.MergedBy != "monalisa" {
		t.Errorf("merged %+v", got)
	}
	if err := w.DeleteBranch(ctx, "octo/hello", "feature"); err != nil {
		t.Fatal(err)
	}
	if err := w.DeleteBranch(ctx, "octo/hello", "feature"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("second delete: %v", err)
	}

	repo.Branches["two"] = strings.Repeat("2", 40)
	server.AddPull(repo, "two", "Two", "")
	if err := w.SetPullRequestState(ctx, "octo/hello", scm.PullRequestRef{Number: 2}, "CLOSED"); err != nil {
		t.Fatal(err)
	}
	if err := w.SetPullRequestState(ctx, "octo/hello", scm.PullRequestRef{Number: 2}, "OPEN"); err != nil {
		t.Fatal(err)
	}
	if got, _ := w.PullRequestTarget(ctx, "octo/hello", 2); got.State != "OPEN" {
		t.Errorf("reopened %+v", got)
	}

	server.SetCompare(repo, "main", "two", fakegithub.CompareCommit{SHA: "1", Message: "one"}, fakegithub.CompareCommit{SHA: "2", Message: "two"})
	commits, err := w.CompareCommits(ctx, "octo/hello", "main", "two", 0)
	if err != nil || len(commits) != 2 || commits[0].Message != "one" || commits[1].Message != "two" {
		t.Errorf("compare %+v, %v", commits, err)
	}
}
