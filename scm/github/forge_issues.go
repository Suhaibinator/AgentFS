package github

import (
	"context"

	"github.com/Suhaibinator/AgentFS/scm"
)

// Owner: group G3 (issues). Replace each stub with an implementation.

// ListIssues implements scm.IssueTracker.
func (p *Provider) ListIssues(ctx context.Context, repo string, opts scm.IssueListOptions) (*scm.IssueList, error) {
	return nil, notImplemented("issue list")
}

// Issue implements scm.IssueTracker.
func (p *Provider) Issue(ctx context.Context, repo string, number int, fields []string) (*scm.Issue, error) {
	return nil, notImplemented("issue view")
}

// CreateIssue implements scm.IssueTracker.
func (p *Provider) CreateIssue(ctx context.Context, repo string, in scm.IssueCreate) (*scm.Issue, error) {
	return nil, notImplemented("issue create")
}

// SetIssueState implements scm.IssueTracker.
func (p *Provider) SetIssueState(ctx context.Context, repo string, number int, in scm.IssueStateChange) error {
	return notImplemented("issue state")
}
