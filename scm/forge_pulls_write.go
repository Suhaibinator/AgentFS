package scm

import "context"

// PullRequestWriter changes pull requests.
// Owner: group G2 (gh pr create/edit/ready/review/merge/close/reopen).
//
// Callers make writes retry-safe: before creating, they look for an
// identical object written by the same actor since the invocation was
// prepared (see Invocation). Implementations report a create that conflicts
// with an existing object with an error wrapping ErrAlreadyExists.
type PullRequestWriter interface {
	CreatePullRequest(ctx context.Context, repo string, in PullRequestCreate) (*PullRequest, error)
	EditPullRequest(ctx context.Context, repo string, number int, in PullRequestEdit) (*PullRequest, error)
	// SetPullRequestDraft converts to draft (true) or marks ready (false).
	SetPullRequestDraft(ctx context.Context, repo string, number int, draft bool) error
	ListPullRequestReviews(ctx context.Context, repo string, number int) ([]Review, error)
	CreatePullRequestReview(ctx context.Context, repo string, number int, in ReviewCreate) (*Review, error)
	MergePullRequest(ctx context.Context, repo string, number int, in PullRequestMerge) (*MergeResult, error)
	// SetPullRequestState closes ("CLOSED") or reopens ("OPEN").
	SetPullRequestState(ctx context.Context, repo string, number int, state string) error
	// DeleteBranch deletes a branch of repo. Hosts gate this separately.
	DeleteBranch(ctx context.Context, repo, branch string) error
}

// PullRequestCreate creates a pull request. Head is "branch" or
// "owner:branch".
type PullRequestCreate struct {
	Title, Body string
	Base, Head  string
	Draft       bool
	// MaintainerCanModify defaults to true in gh.
	MaintainerCanModify bool
	Labels              []string
	Reviewers           []string // users or org/team slugs
	Assignees           []string
	Milestone           string
}

// PullRequestEdit changes metadata. Nil pointers and empty slices leave the
// corresponding value unchanged.
type PullRequestEdit struct {
	Title, Body, Base, Milestone  *string
	AddLabels, RemoveLabels       []string
	AddReviewers, RemoveReviewers []string
	AddAssignees, RemoveAssignees []string
}

// ReviewCreate submits a review. Event is APPROVE, REQUEST_CHANGES or
// COMMENT. CommitOID optionally pins the reviewed head.
type ReviewCreate struct {
	Event     string
	Body      string
	CommitOID string
}

// PullRequestMerge merges a pull request. Method is "merge", "squash" or
// "rebase". ExpectedHeadOID makes the merge conditional on the head commit.
type PullRequestMerge struct {
	Method          string
	Subject, Body   string
	ExpectedHeadOID string
}

// MergeResult reports a merge.
type MergeResult struct {
	SHA     string
	Merged  bool
	Message string
}
