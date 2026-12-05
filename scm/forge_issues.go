package scm

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"time"
)

// The JSON shapes in this file follow GitHub CLI v2.106.1's --json output
// for issues (MIT License, Copyright (c) 2019 GitHub Inc., github.com/cli/cli
// api/queries_issue.go, api/export_pr.go, api/reaction_groups.go and
// api/queries_comments.go).

// IssueTracker reads and changes issues.
// Owner: group G3 (gh issue list/view/create/comment/close/reopen).
type IssueTracker interface {
	// ListIssues lists issues (never pull requests). Search, as in
	// PullRequestReader, carries no repository scope qualifiers; the
	// implementation scopes it to repo.
	ListIssues(ctx context.Context, repo string, opts IssueListOptions) (*IssueList, error)
	// Issue returns one issue. GitHub numbers issues and pull requests
	// together and, like gh issue view, Issue also returns a pull request
	// seen as an issue, with IsPullRequest set. A missing number wraps
	// fs.ErrNotExist. fields lists the requested gh --json fields; empty
	// selects the fields gh issue view prints.
	Issue(ctx context.Context, repo string, number int, fields []string) (*Issue, error)
	// CreateIssue creates an issue. Unknown labels, assignees or milestones
	// fail before anything is created, with gh's messages.
	CreateIssue(ctx context.Context, repo string, in IssueCreate) (*Issue, error)
	// SetIssueState closes or reopens an issue or pull request.
	SetIssueState(ctx context.Context, repo string, number int, in IssueStateChange) error
}

// IssueListOptions filters ListIssues. State is "open", "closed" or "all".
// A nonzero Since limits results to issues created at or after it (used for
// retry checks); such a listing never uses the search API, whose index lags.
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
	Issues     []Issue
	TotalCount int
	// SearchCapped reports a search whose limit exceeds the 1000 results
	// the search API returns.
	SearchCapped bool
}

// IssueCreate creates an issue. Labels are names, assignees logins and the
// milestone a title.
type IssueCreate struct {
	Title, Body string
	Labels      []string
	Assignees   []string
	Milestone   string
}

// IssueStateChange closes (State "CLOSED", Reason "", "completed",
// "not planned" or "duplicate") or reopens (State "OPEN") an issue or pull
// request. ID is the target's node ID when known, which saves a lookup, and
// PullRequest reports that the target is a pull request. DuplicateOf is the
// node ID of the issue that a duplicate duplicates.
type IssueStateChange struct {
	State       string
	Reason      string
	ID          string
	PullRequest bool
	DuplicateOf string
}

// Issue is an issue (or, from IssueTracker.Issue, a pull request seen as an
// issue). Fields that were not requested may be zero.
type Issue struct {
	ID          string        `json:"id"`
	Number      int           `json:"number"`
	Title       string        `json:"title"`
	Body        string        `json:"body"`
	State       string        `json:"state"` // OPEN or CLOSED
	StateReason string        `json:"stateReason"`
	Closed      bool          `json:"closed"`
	URL         string        `json:"url"`
	Author      IssueAuthor   `json:"author"`
	Assignees   []IssueUser   `json:"assignees"`
	Labels      []Label       `json:"labels"`
	Milestone   *Milestone    `json:"milestone"`
	Comments    IssueComments `json:"comments"`
	// ProjectCards are classic project cards, which GitHub has retired.
	ProjectCards                   []IssueProjectCard        `json:"projectCards"`
	ProjectItems                   []IssueProjectItem        `json:"projectItems"`
	ReactionGroups                 IssueReactionGroups       `json:"reactionGroups"`
	IsPinned                       bool                      `json:"isPinned"`
	CreatedAt                      time.Time                 `json:"createdAt"`
	UpdatedAt                      time.Time                 `json:"updatedAt"`
	ClosedAt                       *time.Time                `json:"closedAt"`
	ClosedByPullRequestsReferences []IssueClosingPullRequest `json:"closedByPullRequestsReferences"`
	IssueType                      *IssueType                `json:"issueType"`
	Parent                         *IssueLink                `json:"parent"`
	SubIssues                      IssueLinks                `json:"subIssues"`
	SubIssuesSummary               IssueSubIssuesSummary     `json:"subIssuesSummary"`
	BlockedBy                      IssueLinks                `json:"blockedBy"`
	Blocking                       IssueLinks                `json:"blocking"`

	// IsPullRequest reports a pull request returned by IssueTracker.Issue.
	IsPullRequest bool `json:"-"`
	// CommentCount, AssigneeCount and ProjectCount are totals, which may
	// exceed the number of items fetched.
	CommentCount  int `json:"-"`
	AssigneeCount int `json:"-"`
	ProjectCount  int `json:"-"`
}

// IssueAuthor is an issue author. gh exports users as {id, is_bot, login,
// name} and, because only users carry an ID in its queries, other actors as
// a bot named "app/LOGIN".
type IssueAuthor struct {
	ID    string
	Login string
	Name  string
}

// MarshalJSON writes gh's author shape.
func (a IssueAuthor) MarshalJSON() ([]byte, error) {
	if a.ID == "" {
		return issueJSON(map[string]any{"is_bot": true, "login": "app/" + a.Login})
	}
	return issueJSON(map[string]any{"is_bot": false, "login": a.Login, "id": a.ID, "name": a.Name})
}

// DisplayName ports gh's display name for users: "login (Name)" when the
// user has a name, and "Copilot (AI)" for Copilot's accounts.
func (a IssueAuthor) DisplayName() string {
	switch a.Login {
	case "copilot-pull-request-reviewer", "copilot-swe-agent", "Copilot":
		return "Copilot (AI)"
	}
	if a.Name != "" {
		return a.Login + " (" + a.Name + ")"
	}
	return a.Login
}

// IssueUser is an assignee, in the shape of gh's GitHubUser.
type IssueUser struct {
	ID         string `json:"id"`
	Login      string `json:"login"`
	Name       string `json:"name"`
	DatabaseID int64  `json:"databaseId"`
}

// IssueComments are an issue's conversation comments in creation order.
type IssueComments []IssueComment

// IssueComment is a conversation comment in the shape gh exports for the
// comments field.
type IssueComment struct {
	ID                  string              `json:"id"`
	Author              IssueCommentAuthor  `json:"author"`
	AuthorAssociation   string              `json:"authorAssociation"`
	Body                string              `json:"body"`
	CreatedAt           time.Time           `json:"createdAt"`
	IncludesCreatedEdit bool                `json:"includesCreatedEdit"`
	IsMinimized         bool                `json:"isMinimized"`
	MinimizedReason     string              `json:"minimizedReason"`
	ReactionGroups      IssueReactionGroups `json:"reactionGroups"`
	URL                 string              `json:"url,omitempty"`
	ViewerDidAuthor     bool                `json:"viewerDidAuthor"`
}

// IssueCommentAuthor is a comment author; gh exports only the login.
type IssueCommentAuthor struct {
	Login string `json:"login"`
}

// IssueReactionGroups are reaction counts. Like gh, JSON leaves out groups
// without reactions.
type IssueReactionGroups []IssueReactionGroup

// IssueReactionGroup counts one reaction, such as THUMBS_UP.
type IssueReactionGroup struct {
	Content string                  `json:"content"`
	Users   IssueReactionGroupUsers `json:"users"`
}

// IssueReactionGroupUsers holds a reaction count.
type IssueReactionGroupUsers struct {
	TotalCount int `json:"totalCount"`
}

// MarshalJSON omits empty groups, as gh does.
func (rg IssueReactionGroups) MarshalJSON() ([]byte, error) {
	nonEmpty := make([]IssueReactionGroup, 0, len(rg))
	for _, g := range rg {
		if g.Users.TotalCount > 0 {
			nonEmpty = append(nonEmpty, g)
		}
	}
	return issueJSON(nonEmpty)
}

// IssueProjectCard is a classic project card.
type IssueProjectCard struct {
	Project IssueProjectName `json:"project"`
	Column  IssueProjectName `json:"column"`
}

// IssueProjectName names a classic project or column.
type IssueProjectName struct {
	Name string `json:"name"`
}

// IssueProjectItem is a Projects item, exported as gh does: the project's
// title and the item's Status field.
type IssueProjectItem struct {
	Status IssueProjectStatus `json:"status"`
	Title  string             `json:"title"`
}

// IssueProjectStatus is a project item's Status field.
type IssueProjectStatus struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
}

// IssueClosingPullRequest is a pull request that closes an issue when it
// merges.
type IssueClosingPullRequest struct {
	ID         string          `json:"id"`
	Number     int             `json:"number"`
	Repository IssueRepository `json:"repository"`
	URL        string          `json:"url"`
}

// IssueRepository names a repository by ID, name and owner.
type IssueRepository struct {
	ID    string         `json:"id"`
	Name  string         `json:"name"`
	Owner RepositoryUser `json:"owner"`
}

// IssueType is an issue's type.
type IssueType struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Color       string `json:"color"`
}

// IssueLink is a related issue: a parent, sub-issue or dependency.
type IssueLink struct {
	ID     string `json:"id"`
	Number int    `json:"number"`
	State  string `json:"state"`
	Title  string `json:"title"`
	URL    string `json:"url"`
	// Repository is the linked issue's "owner/name".
	Repository string `json:"-"`
}

// Ref returns "owner/name#number", as gh prints related issues.
func (l IssueLink) Ref() string { return l.Repository + "#" + strconv.Itoa(l.Number) }

// IssueLinks is a list of related issues with its total count.
type IssueLinks struct {
	Nodes      []IssueLink `json:"nodes"`
	TotalCount int         `json:"totalCount"`
}

// MarshalJSON writes an empty list rather than null, as gh does.
func (l IssueLinks) MarshalJSON() ([]byte, error) {
	type plain IssueLinks
	if l.Nodes == nil {
		l.Nodes = []IssueLink{}
	}
	return issueJSON(plain(l))
}

// IssueSubIssuesSummary counts sub-issues.
type IssueSubIssuesSummary struct {
	Completed        int     `json:"completed"`
	PercentCompleted float64 `json:"percentCompleted"`
	Total            int     `json:"total"`
}

// issueJSON encodes like gh's exporter, without HTML escaping.
func issueJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}
