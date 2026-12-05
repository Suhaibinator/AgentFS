package github

import (
	"context"

	"github.com/Suhaibinator/AgentFS/scm"
)

// Owner: group G2 (pr-write). Replace each stub with an implementation.

// CreatePullRequest implements scm.PullRequestWriter.
func (p *Provider) CreatePullRequest(ctx context.Context, repo string, in scm.PullRequestCreate) (*scm.PullRequest, error) {
	return nil, notImplemented("pull request create")
}

// EditPullRequest implements scm.PullRequestWriter.
func (p *Provider) EditPullRequest(ctx context.Context, repo string, number int, in scm.PullRequestEdit) (*scm.PullRequest, error) {
	return nil, notImplemented("pull request edit")
}

// SetPullRequestDraft implements scm.PullRequestWriter.
func (p *Provider) SetPullRequestDraft(ctx context.Context, repo string, number int, draft bool) error {
	return notImplemented("pull request draft state")
}

// ListPullRequestReviews implements scm.PullRequestWriter.
func (p *Provider) ListPullRequestReviews(ctx context.Context, repo string, number int) ([]scm.Review, error) {
	return nil, notImplemented("pull request review list")
}

// CreatePullRequestReview implements scm.PullRequestWriter.
func (p *Provider) CreatePullRequestReview(ctx context.Context, repo string, number int, in scm.ReviewCreate) (*scm.Review, error) {
	return nil, notImplemented("pull request review")
}

// MergePullRequest implements scm.PullRequestWriter.
func (p *Provider) MergePullRequest(ctx context.Context, repo string, number int, in scm.PullRequestMerge) (*scm.MergeResult, error) {
	return nil, notImplemented("pull request merge")
}

// SetPullRequestState implements scm.PullRequestWriter.
func (p *Provider) SetPullRequestState(ctx context.Context, repo string, number int, state string) error {
	return notImplemented("pull request state")
}

// DeleteBranch implements scm.PullRequestWriter.
func (p *Provider) DeleteBranch(ctx context.Context, repo, branch string) error {
	return notImplemented("branch deletion")
}
