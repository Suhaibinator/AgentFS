package scm

import (
	"context"
	"time"
)

// IssueTracker reads and changes issues.
// Owner: group G3 (gh issue list/view/create/comment/close/reopen).
type IssueTracker interface {
	// ListIssues lists issues (never pull requests). Search, as in
	// PullRequestReader, carries no repository scope qualifiers.
	ListIssues(ctx context.Context, repo string, opts IssueListOptions) (*IssueList, error)
	// Issue returns one issue. A missing issue wraps fs.ErrNotExist; a pull
	// request number is reported as such by the implementation.
	Issue(ctx context.Context, repo string, number int, fields []string) (*Issue, error)
	CreateIssue(ctx context.Context, repo string, in IssueCreate) (*Issue, error)
	// SetIssueState closes or reopens an issue.
	SetIssueState(ctx context.Context, repo string, number int, in IssueStateChange) error
}

// IssueListOptions filters ListIssues. State is "open", "closed" or "all".
// A nonzero Since limits results to issues created at or after it (used for
// retry checks).
type IssueListOptions struct {
	State     string
	Author    string
	Assignee  string
	Labels    []string
	Mention   string
	Milestone string
	Search    string
	Since     time.Time
	Limit     int
	Fields    []string
}

// IssueList is one page of results.
type IssueList struct {
	Issues       []Issue
	TotalCount   int
	SearchCapped bool
}

// IssueCreate creates an issue.
type IssueCreate struct {
	Title, Body string
	Labels      []string
	Assignees   []string
	Milestone   string
}

// IssueStateChange closes (State "CLOSED", Reason "completed", "not planned"
// or "duplicate") or reopens (State "OPEN") an issue.
type IssueStateChange struct {
	State  string
	Reason string
}

// Issue is an issue. Fields not requested may be zero.
type Issue struct {
	ID          string     `json:"id"`
	Number      int        `json:"number"`
	Title       string     `json:"title"`
	Body        string     `json:"body"`
	State       string     `json:"state"` // OPEN or CLOSED
	StateReason string     `json:"stateReason"`
	Closed      bool       `json:"closed"`
	URL         string     `json:"url"`
	Author      Actor      `json:"author"`
	Assignees   []Actor    `json:"assignees"`
	Labels      []Label    `json:"labels"`
	Milestone   *Milestone `json:"milestone"`
	Comments    []Comment  `json:"comments"`
	IsPinned    bool       `json:"isPinned"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
	ClosedAt    *time.Time `json:"closedAt"`
	// CommentCount is the total number of comments, when known.
	CommentCount int `json:"-"`
}
