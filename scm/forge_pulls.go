package scm

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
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
	// RequiredOnly is accepted for providers that filter remotely; the
	// GitHub provider reports IsRequired on every check instead.
	RequiredOnly bool
}

// ErrNoCommit reports a pull request without a head commit, for which no
// checks can exist.
var ErrNoCommit = errors.New("no commit found on the pull request")

// PullRequestStatusOptions describes the viewer's context for gh pr status.
type PullRequestStatusOptions struct {
	CurrentBranch string
	HeadOwner     string
	// Fields lists requested --json fields; empty selects the fields gh pr
	// status prints (plus Mergeable when ConflictStatus is set).
	Fields         []string
	ConflictStatus bool
	// Limit bounds each section; zero means gh's 10.
	Limit int
}

// PullRequestStatus holds the sections of gh pr status.
type PullRequestStatus struct {
	// CurrentPR is the most recent pull request whose head is
	// opts.CurrentBranch, or nil.
	CurrentPR       *PullRequest
	CreatedByViewer []PullRequest
	ReviewRequested []PullRequest
	// CreatedByViewerCount and ReviewRequestedCount are the search totals,
	// which may exceed the pull requests returned.
	CreatedByViewerCount int
	ReviewRequestedCount int
	// DefaultBranch is the repository's default branch.
	DefaultBranch string
}

// PullRequest is a pull request. Fields not requested may be zero.
//
// The json tags name gh's --json fields; MarshalJSON renders the nested
// values in the shapes GitHub CLI v2.106.1 exports (api/export_pr.go and
// the types it encodes), so jq filters written for gh work unchanged.
type PullRequest struct {
	ID                   string            `json:"id"`
	FullDatabaseID       string            `json:"fullDatabaseId"`
	Number               int               `json:"number"`
	Title                string            `json:"title"`
	Body                 string            `json:"body"`
	State                string            `json:"state"` // OPEN, CLOSED or MERGED
	Closed               bool              `json:"closed"`
	URL                  string            `json:"url"`
	IsDraft              bool              `json:"isDraft"`
	Author               Actor             `json:"author"`
	BaseRefName          string            `json:"baseRefName"`
	BaseRefOid           string            `json:"baseRefOid"`
	HeadRefName          string            `json:"headRefName"`
	HeadRefOid           string            `json:"headRefOid"`
	HeadRepository       *RepoRef          `json:"headRepository"`
	HeadRepositoryOwner  Actor             `json:"headRepositoryOwner"`
	IsCrossRepository    bool              `json:"isCrossRepository"`
	MaintainerCanModify  bool              `json:"maintainerCanModify"`
	Mergeable            string            `json:"mergeable"` // MERGEABLE, CONFLICTING or UNKNOWN
	MergeStateStatus     string            `json:"mergeStateStatus"`
	ReviewDecision       string            `json:"reviewDecision"`
	Additions            int               `json:"additions"`
	Deletions            int               `json:"deletions"`
	ChangedFiles         int               `json:"changedFiles"`
	CreatedAt            time.Time         `json:"createdAt"`
	UpdatedAt            time.Time         `json:"updatedAt"`
	ClosedAt             *time.Time        `json:"closedAt"`
	MergedAt             *time.Time        `json:"mergedAt"`
	MergedBy             *Actor            `json:"mergedBy"`
	MergeCommit          *CommitRef        `json:"mergeCommit"`
	PotentialMergeCommit *CommitRef        `json:"potentialMergeCommit"`
	AutoMergeRequest     *AutoMergeRequest `json:"autoMergeRequest"`
	Assignees            []Actor           `json:"assignees"`
	Labels               []Label           `json:"labels"`
	Milestone            *Milestone        `json:"milestone"`
	Comments             []Comment         `json:"comments"`
	Reviews              []Review          `json:"reviews"`
	LatestReviews        []Review          `json:"latestReviews"`
	// ReviewRequests are users (Type "User"), bots ("Bot") and teams
	// ("Team", Login "ORG/SLUG", Name the team name).
	ReviewRequests          []Actor           `json:"reviewRequests"`
	Commits                 []PRCommit        `json:"commits"`
	Files                   []PullRequestFile `json:"files"`
	StatusCheckRollup       []Check           `json:"statusCheckRollup"`
	ClosingIssuesReferences []IssueReference  `json:"closingIssuesReferences"`
	ProjectCards            []ProjectCard     `json:"projectCards"`
	ProjectItems            []ProjectItem     `json:"projectItems"`
	ReactionGroups          []ReactionGroup   `json:"reactionGroups"`

	// CommitsCount is the total number of commits (gh's commitsCount).
	CommitsCount int `json:"-"`
	// AssigneesCount, LabelsCount, ProjectItemsCount and ProjectCardsCount are
	// connection totals, which may exceed the nodes returned.
	AssigneesCount    int `json:"-"`
	LabelsCount       int `json:"-"`
	ProjectItemsCount int `json:"-"`
	ProjectCardsCount int `json:"-"`
	// CommentReactions holds each comment's reaction groups by comment ID,
	// because the shared Comment type does not carry them.
	CommentReactions map[string][]ReactionGroup `json:"-"`
	// RequiresStrictStatusChecks and RequiredApprovingReviewCount describe
	// the base branch protection, when requested by gh pr status.
	RequiresStrictStatusChecks   bool `json:"-"`
	RequiredApprovingReviewCount int  `json:"-"`
}

// HeadLabel returns the head branch, qualified with the head repository
// owner for cross-repository pull requests, as gh prints it.
func (pr *PullRequest) HeadLabel() string {
	if pr.IsCrossRepository {
		return pr.HeadRepositoryOwner.Login + ":" + pr.HeadRefName
	}
	return pr.HeadRefName
}

// RepoRef names a repository in pull request metadata.
type RepoRef struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	NameWithOwner string `json:"nameWithOwner"`
}

// CommitRef names a commit.
type CommitRef struct {
	OID string `json:"oid"`
}

// AutoMergeRequest describes enabled auto-merge.
type AutoMergeRequest struct {
	AuthorEmail    *string   `json:"authorEmail"`
	CommitBody     *string   `json:"commitBody"`
	CommitHeadline *string   `json:"commitHeadline"`
	MergeMethod    string    `json:"mergeMethod"` // MERGE, REBASE or SQUASH
	EnabledAt      time.Time `json:"enabledAt"`
	EnabledBy      Actor     `json:"enabledBy"`
}

// PRCommit is a commit on a pull request.
type PRCommit struct {
	OID             string         `json:"oid"`
	MessageHeadline string         `json:"messageHeadline"`
	MessageBody     string         `json:"messageBody"`
	CommittedDate   time.Time      `json:"committedDate"`
	AuthoredDate    time.Time      `json:"authoredDate"`
	Authors         []CommitAuthor `json:"authors"`
}

// CommitAuthor is a Git commit author and the account it maps to.
type CommitAuthor struct {
	Name  string `json:"name"`
	Email string `json:"email"`
	ID    string `json:"id"`
	Login string `json:"login"`
}

// PullRequestFile is a changed file.
type PullRequestFile struct {
	Path       string `json:"path"`
	Additions  int    `json:"additions"`
	Deletions  int    `json:"deletions"`
	ChangeType string `json:"changeType"`
}

// IssueReference is an issue a pull request closes.
type IssueReference struct {
	ID         string `json:"id"`
	Number     int    `json:"number"`
	URL        string `json:"url"`
	Repository struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Owner struct {
			ID    string `json:"id"`
			Login string `json:"login"`
		} `json:"owner"`
	} `json:"repository"`
}

// ProjectCard is a classic project card.
type ProjectCard struct {
	Project struct {
		Name string `json:"name"`
	} `json:"project"`
	Column struct {
		Name string `json:"name"`
	} `json:"column"`
}

// ProjectItem is a Projects (v2) item and its Status field.
type ProjectItem struct {
	ID           string
	ProjectID    string
	ProjectTitle string
	StatusID     string
	StatusName   string
}

// ReactionGroup counts one kind of reaction.
type ReactionGroup struct {
	Content string `json:"content"`
	Users   struct {
		TotalCount int `json:"totalCount"`
	} `json:"users"`
}

// Review is a pull request review.
type Review struct {
	ID                  string          `json:"id"`
	Author              Actor           `json:"author"`
	AuthorAssociation   string          `json:"authorAssociation"`
	Body                string          `json:"body"`
	SubmittedAt         *time.Time      `json:"submittedAt"`
	IncludesCreatedEdit bool            `json:"includesCreatedEdit"`
	ReactionGroups      []ReactionGroup `json:"reactionGroups"`
	State               string          `json:"state"` // APPROVED, CHANGES_REQUESTED, COMMENTED, DISMISSED, PENDING
	CommitOID           string          `json:"-"`
	URL                 string          `json:"-"`
	DatabaseID          int64           `json:"-"`
}

// Check is a check run (Kind "CheckRun") or commit status (Kind
// "StatusContext") on a pull request's head commit, as GitHub's
// statusCheckRollup reports it. Name is the check run name or the status
// context; Link is the details URL or target URL. Status, Conclusion,
// StartedAt and CompletedAt are set for check runs; State and CreatedAt for
// statuses.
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
	CreatedAt   *time.Time `json:"createdAt"`
	IsRequired  bool       `json:"isRequired"`
}

func timeValue(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// ghAuthor renders an author as gh's api.Author does: accounts without a
// node ID (bots and apps) become "app/LOGIN".
func ghAuthor(a Actor) any {
	if a.ID == "" {
		return map[string]any{"is_bot": true, "login": "app/" + a.Login}
	}
	return map[string]any{"is_bot": false, "login": a.Login, "id": a.ID, "name": a.Name}
}

type ghLogin struct {
	Login string `json:"login"`
}

type ghOwner struct {
	ID    string `json:"id,omitempty"`
	Name  string `json:"name,omitempty"`
	Login string `json:"login"`
}

type ghUser struct {
	ID         string `json:"id"`
	Login      string `json:"login"`
	Name       string `json:"name"`
	DatabaseID int64  `json:"databaseId"`
}

type ghComment struct {
	ID                  string          `json:"id"`
	Author              ghLogin         `json:"author"`
	AuthorAssociation   string          `json:"authorAssociation"`
	Body                string          `json:"body"`
	CreatedAt           time.Time       `json:"createdAt"`
	IncludesCreatedEdit bool            `json:"includesCreatedEdit"`
	IsMinimized         bool            `json:"isMinimized"`
	MinimizedReason     string          `json:"minimizedReason"`
	ReactionGroups      []ReactionGroup `json:"reactionGroups"`
	URL                 string          `json:"url,omitempty"`
	ViewerDidAuthor     bool            `json:"viewerDidAuthor"`
}

type ghReview struct {
	ID                  string          `json:"id"`
	Author              ghLogin         `json:"author"`
	AuthorAssociation   string          `json:"authorAssociation"`
	Body                string          `json:"body"`
	SubmittedAt         *time.Time      `json:"submittedAt"`
	IncludesCreatedEdit bool            `json:"includesCreatedEdit"`
	ReactionGroups      []ReactionGroup `json:"reactionGroups"`
	State               string          `json:"state"`
	URL                 string          `json:"url,omitempty"`
	Commit              CommitRef       `json:"commit"`
}

type ghAutoMerge struct {
	AuthorEmail    *string   `json:"authorEmail"`
	CommitBody     *string   `json:"commitBody"`
	CommitHeadline *string   `json:"commitHeadline"`
	MergeMethod    string    `json:"mergeMethod"`
	EnabledAt      time.Time `json:"enabledAt"`
	EnabledBy      any       `json:"enabledBy"`
}

type ghMilestone struct {
	Number      int        `json:"number"`
	Title       string     `json:"title"`
	Description string     `json:"description"`
	DueOn       *time.Time `json:"dueOn"`
}

func ghReviews(reviews []Review) []ghReview {
	if reviews == nil {
		return []ghReview{}
	}
	out := make([]ghReview, len(reviews))
	for i, r := range reviews {
		out[i] = ghReview{
			ID: r.ID, Author: ghLogin{r.Author.Login}, AuthorAssociation: r.AuthorAssociation, Body: r.Body,
			SubmittedAt: r.SubmittedAt, IncludesCreatedEdit: r.IncludesCreatedEdit, ReactionGroups: r.ReactionGroups,
			State: r.State, URL: r.URL, Commit: CommitRef{OID: r.CommitOID},
		}
	}
	return out
}

// exportChecks renders statusCheckRollup as gh's PullRequest.ExportData:
// null when the pull request has no head commit (checks is nil), otherwise
// one object per check run or status, which is [] for a head commit without
// checks.
func exportChecks(checks []Check) any {
	if checks == nil {
		return nil
	}
	out := make([]any, len(checks))
	for i, c := range checks {
		if c.Kind == "CheckRun" {
			out[i] = map[string]any{
				"__typename": c.Kind, "name": c.Name, "workflowName": c.Workflow, "status": c.Status,
				"conclusion": c.Conclusion, "startedAt": timeValue(c.StartedAt), "completedAt": timeValue(c.CompletedAt),
				"detailsUrl": c.Link,
			}
		} else {
			out[i] = map[string]any{
				"__typename": c.Kind, "context": c.Name, "state": c.State, "targetUrl": c.Link,
				"startedAt": timeValue(c.CreatedAt),
			}
		}
	}
	return out
}

// MarshalJSON renders every --json field of the pull request in the shape
// gh exports it.
func (pr PullRequest) MarshalJSON() ([]byte, error) {
	data := map[string]any{
		"id": pr.ID, "fullDatabaseId": pr.FullDatabaseID, "number": pr.Number, "title": pr.Title,
		"body": pr.Body, "state": pr.State, "closed": pr.Closed, "url": pr.URL, "isDraft": pr.IsDraft,
		"author": ghAuthor(pr.Author), "baseRefName": pr.BaseRefName, "baseRefOid": pr.BaseRefOid,
		"headRefName": pr.HeadRefName, "headRefOid": pr.HeadRefOid, "isCrossRepository": pr.IsCrossRepository,
		"maintainerCanModify": pr.MaintainerCanModify, "mergeable": pr.Mergeable,
		"mergeStateStatus": pr.MergeStateStatus, "reviewDecision": pr.ReviewDecision,
		"additions": pr.Additions, "deletions": pr.Deletions, "changedFiles": pr.ChangedFiles,
		"createdAt": pr.CreatedAt, "updatedAt": pr.UpdatedAt, "closedAt": pr.ClosedAt, "mergedAt": pr.MergedAt,
		"mergeCommit": pr.MergeCommit, "potentialMergeCommit": pr.PotentialMergeCommit,
		"headRepositoryOwner": ghOwner{ID: pr.HeadRepositoryOwner.ID, Name: pr.HeadRepositoryOwner.Name, Login: pr.HeadRepositoryOwner.Login},
		"headRepository":      pr.HeadRepository,
		"statusCheckRollup":   exportChecks(pr.StatusCheckRollup),
		"reviews":             ghReviews(pr.Reviews),
		"latestReviews":       ghReviews(pr.LatestReviews),
		"files":               nonNil(pr.Files),
		"labels":              nonNil(pr.Labels),
		"projectCards":        nonNil(pr.ProjectCards),
		"reactionGroups":      nonNil(pr.ReactionGroups),
	}
	if pr.MergedBy != nil {
		data["mergedBy"] = ghAuthor(*pr.MergedBy)
	} else {
		data["mergedBy"] = nil
	}
	if a := pr.AutoMergeRequest; a != nil {
		data["autoMergeRequest"] = ghAutoMerge{AuthorEmail: a.AuthorEmail, CommitBody: a.CommitBody, CommitHeadline: a.CommitHeadline,
			MergeMethod: a.MergeMethod, EnabledAt: a.EnabledAt, EnabledBy: ghAuthor(a.EnabledBy)}
	} else {
		data["autoMergeRequest"] = nil
	}
	if m := pr.Milestone; m != nil {
		data["milestone"] = ghMilestone{Number: m.Number, Title: m.Title, Description: m.Description, DueOn: m.DueOn}
	} else {
		data["milestone"] = nil
	}
	assignees := make([]ghUser, len(pr.Assignees))
	for i, a := range pr.Assignees {
		assignees[i] = ghUser{ID: a.ID, Login: a.Login, Name: a.Name, DatabaseID: a.DatabaseID}
	}
	data["assignees"] = assignees
	comments := make([]ghComment, len(pr.Comments))
	for i, c := range pr.Comments {
		comments[i] = ghComment{
			ID: c.ID, Author: ghLogin{c.Author.Login}, AuthorAssociation: c.AuthorAssociation, Body: c.Body,
			CreatedAt: c.CreatedAt, IncludesCreatedEdit: c.IncludesCreatedEdit, IsMinimized: c.IsMinimized,
			MinimizedReason: c.MinimizedReason, ReactionGroups: pr.CommentReactions[c.ID], URL: c.URL,
			ViewerDidAuthor: c.ViewerDidAuthor,
		}
	}
	data["comments"] = comments
	requests := make([]any, 0, len(pr.ReviewRequests))
	for _, r := range pr.ReviewRequests {
		switch r.Type {
		case "User":
			requests = append(requests, map[string]string{"__typename": r.Type, "login": r.Login})
		case "Team":
			requests = append(requests, map[string]string{"__typename": r.Type, "name": r.Name, "slug": r.Login})
		}
	}
	data["reviewRequests"] = requests
	commits := make([]any, len(pr.Commits))
	for i, c := range pr.Commits {
		authors := make([]any, len(c.Authors))
		for j, a := range c.Authors {
			authors[j] = map[string]any{"name": a.Name, "email": a.Email, "id": a.ID, "login": a.Login}
		}
		commits[i] = map[string]any{
			"oid": c.OID, "messageHeadline": c.MessageHeadline, "messageBody": c.MessageBody,
			"committedDate": c.CommittedDate, "authoredDate": c.AuthoredDate, "authors": authors,
		}
	}
	data["commits"] = commits
	closing := make([]any, len(pr.ClosingIssuesReferences))
	for i, n := range pr.ClosingIssuesReferences {
		closing[i] = map[string]any{
			"id": n.ID, "number": n.Number, "url": n.URL,
			"repository": map[string]any{
				"id": n.Repository.ID, "name": n.Repository.Name,
				"owner": map[string]any{"id": n.Repository.Owner.ID, "login": n.Repository.Owner.Login},
			},
		}
	}
	data["closingIssuesReferences"] = closing
	items := make([]any, len(pr.ProjectItems))
	for i, n := range pr.ProjectItems {
		items[i] = map[string]any{
			"status": map[string]string{"optionId": n.StatusID, "name": n.StatusName},
			"title":  n.ProjectTitle,
		}
	}
	data["projectItems"] = items
	return marshalNoEscape(data)
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// marshalNoEscape encodes like gh's exporter, without HTML escaping.
func marshalNoEscape(v any) ([]byte, error) {
	var b strings.Builder
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return nil, err
	}
	return []byte(strings.TrimSuffix(b.String(), "\n")), nil
}
