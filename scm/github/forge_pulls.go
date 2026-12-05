package github

import (
	"context"

	"github.com/Suhaibinator/AgentFS/scm"
)

// Owner: group G1 (pr-read). Replace each stub with an implementation. Build
// GraphQL queries with p.graphQL and REST requests with p.request; keep all
// request construction in this package.

// ListPullRequests implements scm.PullRequestReader.
func (p *Provider) ListPullRequests(ctx context.Context, repo string, opts scm.PullRequestListOptions) (*scm.PullRequestList, error) {
	return nil, notImplemented("pull request list")
}

// PullRequest implements scm.PullRequestReader.
func (p *Provider) PullRequest(ctx context.Context, repo string, number int, fields []string) (*scm.PullRequest, error) {
	return nil, notImplemented("pull request view")
}

// PullRequestForBranch implements scm.PullRequestReader.
func (p *Provider) PullRequestForBranch(ctx context.Context, repo string, opts scm.PullRequestBranchOptions) (*scm.PullRequest, error) {
	return nil, notImplemented("pull request lookup by branch")
}

// PullRequestDiff implements scm.PullRequestReader.
func (p *Provider) PullRequestDiff(ctx context.Context, repo string, number int, opts scm.PullRequestDiffOptions) ([]byte, error) {
	return nil, notImplemented("pull request diff")
}

// PullRequestFiles implements scm.PullRequestReader.
func (p *Provider) PullRequestFiles(ctx context.Context, repo string, number int) ([]scm.PullRequestFile, error) {
	return nil, notImplemented("pull request files")
}

// PullRequestChecks implements scm.PullRequestReader.
func (p *Provider) PullRequestChecks(ctx context.Context, repo string, number int, opts scm.PullRequestChecksOptions) ([]scm.Check, error) {
	return nil, notImplemented("pull request checks")
}

// PullRequestStatus implements scm.PullRequestReader.
func (p *Provider) PullRequestStatus(ctx context.Context, repo string, opts scm.PullRequestStatusOptions) (*scm.PullRequestStatus, error) {
	return nil, notImplemented("pull request status")
}
