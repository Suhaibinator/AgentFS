package scm

import (
	"context"
	"errors"
	"time"
)

// PullRequestWriter changes pull requests.
// Owner: group G2 (gh pr create/edit/ready/comment/review/merge/close/reopen/checkout).
//
// The interface carries its own reads (PullRequestTarget and
// PullRequestTargetsForHead), so write commands depend only on the state
// they act on, independently of PullRequestReader.
//
// Callers make writes retry-safe: before creating, they look for an
// identical object written by the same actor since the invocation was
// prepared (see Invocation). Implementations report a create that conflicts
// with an existing object with an error wrapping ErrAlreadyExists.
type PullRequestWriter interface {
	// PullRequestTarget returns the pull request a write acts on. A missing
	// pull request wraps fs.ErrNotExist.
	PullRequestTarget(ctx context.Context, repo string, number int) (*PullRequestTarget, error)
	// PullRequestTargetsForHead lists up to 30 pull requests whose head
	// branch is named branch, newest first, optionally limited to states
	// (OPEN, CLOSED, MERGED).
	PullRequestTargetsForHead(ctx context.Context, repo, branch string, states []string) (*PullRequestTargets, error)
	// CompareCommits lists the commits reachable from head but not from
	// base, oldest first, at most limit (zero means the host's maximum).
	CompareCommits(ctx context.Context, repo, base, head string, limit int) ([]Commit, error)

	// CreatePullRequest opens a pull request and applies its labels,
	// assignees, milestone and review requests. Unknown labels, users, teams
	// or milestones fail before anything is created. A pull request that
	// already exists for the same head and base wraps ErrAlreadyExists.
	CreatePullRequest(ctx context.Context, repo string, in PullRequestCreate) (*PullRequestTarget, error)
	// EditPullRequest changes metadata. Unknown labels, users, teams or
	// milestones fail before anything changes.
	EditPullRequest(ctx context.Context, repo string, pr PullRequestRef, in PullRequestEdit) error
	// SetPullRequestDraft converts to draft (true) or marks ready (false).
	SetPullRequestDraft(ctx context.Context, repo string, pr PullRequestRef, draft bool) error
	// ListPullRequestReviews lists submitted reviews in submission order.
	ListPullRequestReviews(ctx context.Context, repo string, pr PullRequestRef) ([]ReviewRecord, error)
	CreatePullRequestReview(ctx context.Context, repo string, pr PullRequestRef, in ReviewCreate) (*ReviewRecord, error)
	MergePullRequest(ctx context.Context, repo string, pr PullRequestRef, in PullRequestMerge) (*MergeResult, error)
	// SetPullRequestState closes ("CLOSED") or reopens ("OPEN").
	SetPullRequestState(ctx context.Context, repo string, pr PullRequestRef, state string) error
	// DeleteBranch deletes a branch of repo. A branch that does not exist
	// wraps fs.ErrNotExist. Hosts gate this separately.
	DeleteBranch(ctx context.Context, repo, branch string) error
}

// PullRequestRef identifies a pull request by number. ID is its node ID when
// the caller already knows it, which saves the implementation a lookup.
type PullRequestRef struct {
	Number int
	ID     string
}

// PullRequestTarget is the state of a pull request that write commands act
// on and compare against.
type PullRequestTarget struct {
	ID     string
	Number int
	Title  string
	Body   string
	// State is OPEN, CLOSED or MERGED.
	State   string
	URL     string
	IsDraft bool
	Author  Actor

	BaseRefName string
	HeadRefName string
	HeadRefOid  string
	// HeadRepositoryOwner and HeadRepository ("owner/name") describe the
	// head repository; HeadRepository is empty when it was deleted.
	HeadRepositoryOwner string
	HeadRepository      string
	IsCrossRepository   bool
	MaintainerCanModify bool

	// Mergeable is MERGEABLE, CONFLICTING or UNKNOWN. MergeStateStatus is
	// GitHub's merge state, such as CLEAN, BLOCKED, BEHIND or DIRTY.
	Mergeable        string
	MergeStateStatus string

	Labels    []string
	Assignees []string
	// ReviewRequests holds requested user logins and "org/slug" teams.
	ReviewRequests []string
	// Milestone is the milestone title, if any.
	Milestone string

	CreatedAt time.Time
	MergedAt  *time.Time
	MergedBy  string
	// ClosedAt and ClosedBy (a login) describe the last close of a CLOSED
	// pull request.
	ClosedAt *time.Time
	ClosedBy string
}

// Ref returns the pull request's reference.
func (p *PullRequestTarget) Ref() PullRequestRef { return PullRequestRef{Number: p.Number, ID: p.ID} }

// HeadLabel returns "branch" for a same-repository head and "owner:branch"
// for a cross-repository head, as GitHub labels heads.
func (p *PullRequestTarget) HeadLabel() string {
	if p.IsCrossRepository {
		return p.HeadRepositoryOwner + ":" + p.HeadRefName
	}
	return p.HeadRefName
}

// PullRequestTargets are the pull requests for one head branch.
type PullRequestTargets struct {
	PullRequests []PullRequestTarget
	// DefaultBranch is the repository's default branch.
	DefaultBranch string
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
// corresponding value unchanged; a Milestone pointing at "" removes the
// milestone.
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

// ReviewRecord is a submitted pull request review.
type ReviewRecord struct {
	ID     string
	Author string
	Body   string
	// State is APPROVED, CHANGES_REQUESTED, COMMENTED, DISMISSED or PENDING.
	State       string
	SubmittedAt time.Time
	CommitOID   string
	URL         string
}

// PullRequestMerge merges a pull request. Method is "merge", "squash" or
// "rebase". Subject and Body set the merge commit message when non-empty;
// BodySet sends Body even when it is empty. ExpectedHeadOID makes the merge
// conditional on the head commit.
type PullRequestMerge struct {
	Method          string
	Subject, Body   string
	BodySet         bool
	ExpectedHeadOID string
}

// MergeResult reports a merge.
type MergeResult struct {
	SHA    string
	Merged bool
}

// ErrUnknownMetadata reports a label, milestone, user or team that does not
// exist. Writes that fail with it changed nothing.
var ErrUnknownMetadata = errors.New("unknown pull request metadata")
