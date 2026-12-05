package scm

import (
	"context"
	"time"
)

// PullRequestReader reads pull requests.
// Owner: group G1 (gh pr list/view/diff/checks/status).
type PullRequestReader interface {
	// ListPullRequests lists pull requests. When opts.Search is set, or a
	// filter requires it, the implementation uses the host's search API and
	// scopes the query to repo itself; Search never contains repository
	// scope qualifiers (the gh command removes them).
	ListPullRequests(ctx context.Context, repo string, opts PullRequestListOptions) (*PullRequestList, error)
	// PullRequest returns one pull request by number. A missing pull request
	// wraps fs.ErrNotExist.
	PullRequest(ctx context.Context, repo string, number int, fields []string) (*PullRequest, error)
	// PullRequestForBranch finds the most relevant pull request whose head is
	// opts.HeadBranch, preferring open ones as gh does. None wraps
	// fs.ErrNotExist.
	PullRequestForBranch(ctx context.Context, repo string, opts PullRequestBranchOptions) (*PullRequest, error)
	// PullRequestDiff returns the unified diff (or the format-patch series
	// when opts.Patch is set), truncated to opts.MaxBytes when positive.
	PullRequestDiff(ctx context.Context, repo string, number int, opts PullRequestDiffOptions) ([]byte, error)
	// PullRequestFiles lists changed files in the order the host reports.
	PullRequestFiles(ctx context.Context, repo string, number int) ([]PullRequestFile, error)
	// PullRequestChecks returns the status checks and commit statuses for the
	// pull request's head commit.
	PullRequestChecks(ctx context.Context, repo string, number int, opts PullRequestChecksOptions) ([]Check, error)
	// PullRequestStatus gathers the sections of gh pr status.
	PullRequestStatus(ctx context.Context, repo string, opts PullRequestStatusOptions) (*PullRequestStatus, error)
}

// PullRequestListOptions filters ListPullRequests. State is "open",
// "closed", "merged" or "all". Labels must all match. Draft is nil to include
// drafts and ready pull requests alike.
type PullRequestListOptions struct {
	State    string
	Author   string
	Assignee string
	Labels   []string
	Base     string
	Head     string
	Search   string
	Draft    *bool
	Limit    int
	Fields   []string
}

// PullRequestList is one page of results.
type PullRequestList struct {
	PullRequests []PullRequest
	TotalCount   int
	// SearchCapped reports that a search reached the host's result cap.
	SearchCapped bool
}

// PullRequestBranchOptions selects a pull request by its head branch.
type PullRequestBranchOptions struct {
	HeadOwner  string
	HeadBranch string
	BaseBranch string
	// States limits the candidates, for example ["OPEN"]. Empty means all.
	States []string
	Fields []string
}

// PullRequestDiffOptions selects a diff format.
type PullRequestDiffOptions struct {
	Patch    bool
	MaxBytes int64
}

// PullRequestChecksOptions filters checks.
type PullRequestChecksOptions struct {
	RequiredOnly bool
}

// PullRequestStatusOptions describes the viewer's context for gh pr status.
type PullRequestStatusOptions struct {
	CurrentBranch string
	HeadOwner     string
	Fields        []string
	Limit         int
}

// PullRequestStatus holds the sections of gh pr status.
type PullRequestStatus struct {
	CurrentPR       *PullRequest
	CreatedByViewer []PullRequest
	ReviewRequested []PullRequest
}

// PullRequest is a pull request. Fields not requested may be zero.
type PullRequest struct {
	ID                  string            `json:"id"`
	FullDatabaseID      string            `json:"fullDatabaseId"`
	Number              int               `json:"number"`
	Title               string            `json:"title"`
	Body                string            `json:"body"`
	State               string            `json:"state"` // OPEN, CLOSED or MERGED
	Closed              bool              `json:"closed"`
	URL                 string            `json:"url"`
	IsDraft             bool              `json:"isDraft"`
	Author              Actor             `json:"author"`
	BaseRefName         string            `json:"baseRefName"`
	BaseRefOid          string            `json:"baseRefOid"`
	HeadRefName         string            `json:"headRefName"`
	HeadRefOid          string            `json:"headRefOid"`
	HeadRepository      *RepoRef          `json:"headRepository"`
	HeadRepositoryOwner Actor             `json:"headRepositoryOwner"`
	IsCrossRepository   bool              `json:"isCrossRepository"`
	MaintainerCanModify bool              `json:"maintainerCanModify"`
	Mergeable           string            `json:"mergeable"` // MERGEABLE, CONFLICTING or UNKNOWN
	MergeStateStatus    string            `json:"mergeStateStatus"`
	ReviewDecision      string            `json:"reviewDecision"`
	Additions           int               `json:"additions"`
	Deletions           int               `json:"deletions"`
	ChangedFiles        int               `json:"changedFiles"`
	CreatedAt           time.Time         `json:"createdAt"`
	UpdatedAt           time.Time         `json:"updatedAt"`
	ClosedAt            *time.Time        `json:"closedAt"`
	MergedAt            *time.Time        `json:"mergedAt"`
	MergedBy            *Actor            `json:"mergedBy"`
	MergeCommit         *CommitRef        `json:"mergeCommit"`
	Assignees           []Actor           `json:"assignees"`
	Labels              []Label           `json:"labels"`
	Milestone           *Milestone        `json:"milestone"`
	Comments            []Comment         `json:"comments"`
	Reviews             []Review          `json:"reviews"`
	LatestReviews       []Review          `json:"latestReviews"`
	ReviewRequests      []Actor           `json:"reviewRequests"`
	Commits             []PRCommit        `json:"commits"`
	Files               []PullRequestFile `json:"files"`
	StatusCheckRollup   []Check           `json:"statusCheckRollup"`
}

// RepoRef names a repository in pull request metadata.
type RepoRef struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	NameWithOwner string `json:"nameWithOwner,omitempty"`
}

// CommitRef names a commit.
type CommitRef struct {
	OID string `json:"oid"`
}

// PRCommit is a commit on a pull request.
type PRCommit struct {
	OID             string    `json:"oid"`
	MessageHeadline string    `json:"messageHeadline"`
	MessageBody     string    `json:"messageBody"`
	CommittedDate   time.Time `json:"committedDate"`
	AuthoredDate    time.Time `json:"authoredDate"`
	Authors         []Actor   `json:"authors"`
}

// PullRequestFile is a changed file.
type PullRequestFile struct {
	Path       string `json:"path"`
	Additions  int    `json:"additions"`
	Deletions  int    `json:"deletions"`
	ChangeType string `json:"changeType,omitempty"`
}

// Review is a pull request review.
type Review struct {
	ID                string     `json:"id"`
	Author            Actor      `json:"author"`
	AuthorAssociation string     `json:"authorAssociation"`
	Body              string     `json:"body"`
	SubmittedAt       *time.Time `json:"submittedAt"`
	State             string     `json:"state"` // APPROVED, CHANGES_REQUESTED, COMMENTED, DISMISSED, PENDING
	CommitOID         string     `json:"-"`
	URL               string     `json:"-"`
	DatabaseID        int64      `json:"-"`
}

// Check is a check run or commit status. Kind is "CheckRun" or
// "StatusContext". State uses gh pr checks' vocabulary: for check runs the
// conclusion when completed, otherwise the status; for statuses the state.
type Check struct {
	Kind        string     `json:"__typename"`
	Name        string     `json:"name"`
	Workflow    string     `json:"workflowName"`
	Status      string     `json:"status"`
	Conclusion  string     `json:"conclusion"`
	State       string     `json:"state"`
	Description string     `json:"description"`
	Event       string     `json:"event"`
	Link        string     `json:"detailsUrl"`
	StartedAt   *time.Time `json:"startedAt"`
	CompletedAt *time.Time `json:"completedAt"`
	IsRequired  bool       `json:"isRequired"`
}
