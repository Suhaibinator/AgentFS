package github

// Owner: group G3 (issues). The GraphQL selections, search query format and
// error messages port GitHub CLI v2.106.1 (MIT License, Copyright (c) 2019
// GitHub Inc., github.com/cli/cli api/query_builder.go,
// pkg/cmd/issue/list/http.go, pkg/cmd/issue/shared/lookup.go,
// pkg/cmd/issue/close/close.go and pkg/search/query.go).

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/internal/rest"
)

// maxIssuePages bounds pagination of comments, labels and other nested
// lists, so a pathological issue cannot make a command run unbounded.
const maxIssuePages = 50

// issueViewFields are the fields gh issue view prints without --json.
var issueViewFields = []string{
	"number", "url", "state", "createdAt", "title", "body", "author", "milestone",
	"assignees", "labels", "reactionGroups", "lastComment", "stateReason",
	"issueType", "parent", "subIssues", "subIssuesSummary", "projectItems",
}

// issueOnlyFields are not valid on pull requests.
var issueOnlyFields = []string{
	"isPinned", "stateReason", "closedByPullRequestsReferences", "issueType", "parent",
	"subIssues", "subIssuesSummary", "blockedBy", "blocking",
}

const issueCommentsSelection = `comments(first: 100){nodes{id,author{login,...on User{id,name}},authorAssociation,body,createdAt,includesCreatedEdit,isMinimized,minimizedReason,reactionGroups{content,users{totalCount}},url,viewerDidAuthor},pageInfo{hasNextPage,endCursor},totalCount}`

const issueLinkSelection = `{id,number,title,url,state,repository{nameWithOwner}}`

// issueSelection builds the GraphQL selection for gh --json issue fields,
// as gh's api.IssueGraphQL does. projectItems and projectCards are fetched
// separately (or not at all).
func issueSelection(fields []string, pullRequest bool) string {
	var q []string
	seen := map[string]bool{}
	for _, field := range fields {
		if seen[field] || (pullRequest && slices.Contains(issueOnlyFields, field)) {
			continue
		}
		seen[field] = true
		switch field {
		case "author":
			q = append(q, `author{login,...on User{id,name}}`)
		case "assignees":
			q = append(q, `assignees(first:100){nodes{id,login,name,databaseId},totalCount}`)
		case "labels":
			q = append(q, `labels(first:100){nodes{id,name,description,color},totalCount}`)
		case "milestone":
			q = append(q, `milestone{number,title,description,dueOn}`)
		case "reactionGroups":
			q = append(q, `reactionGroups{content,users{totalCount}}`)
		case "comments":
			q = append(q, issueCommentsSelection)
		case "lastComment":
			q = append(q, `comments(last: 1){nodes{author{login,...on User{id,name}},authorAssociation,body,createdAt,includesCreatedEdit,isMinimized,minimizedReason,reactionGroups{content,users{totalCount}}},totalCount}`)
		case "closedByPullRequestsReferences":
			q = append(q, `closedByPullRequestsReferences(first: 100){nodes{id,number,url,repository{id,name,owner{id,login}}},pageInfo{hasNextPage,endCursor}}`)
		case "issueType":
			q = append(q, `issueType{id,name,description,color}`)
		case "parent":
			q = append(q, `parent`+issueLinkSelection)
		case "subIssues":
			q = append(q, `subIssues(first:100){nodes`+issueLinkSelection+`,totalCount}`)
		case "subIssuesSummary":
			q = append(q, `subIssuesSummary{total,completed,percentCompleted}`)
		case "blockedBy":
			q = append(q, `blockedBy(first:50){nodes`+issueLinkSelection+`,totalCount}`)
		case "blocking":
			q = append(q, `blocking(first:50){nodes`+issueLinkSelection+`,totalCount}`)
		case "projectItems", "projectCards":
			// Not part of the main query.
		case "id", "number", "title", "body", "state", "closed", "url", "createdAt", "updatedAt",
			"closedAt", "isPinned", "stateReason":
			q = append(q, field)
		}
	}
	return strings.Join(q, ",")
}

// gqlIssue is the GraphQL wire shape of an issue or pull request.
type gqlIssue struct {
	// SearchRepository is selected by search queries so results outside the
	// authorized repository can be dropped.
	SearchRepository *struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"searchRepository"`
	Typename    string     `json:"__typename"`
	ID          string     `json:"id"`
	Number      int        `json:"number"`
	Title       string     `json:"title"`
	Body        string     `json:"body"`
	State       string     `json:"state"`
	StateReason string     `json:"stateReason"`
	Closed      bool       `json:"closed"`
	URL         string     `json:"url"`
	IsPinned    bool       `json:"isPinned"`
	CreatedAt   time.Time  `json:"createdAt"`
	UpdatedAt   time.Time  `json:"updatedAt"`
	ClosedAt    *time.Time `json:"closedAt"`
	Author      *gqlActor  `json:"author"`
	Assignees   struct {
		Nodes      []scm.IssueUser `json:"nodes"`
		TotalCount int             `json:"totalCount"`
	} `json:"assignees"`
	Labels struct {
		Nodes      []scm.Label `json:"nodes"`
		TotalCount int         `json:"totalCount"`
	} `json:"labels"`
	Milestone    *scm.Milestone `json:"milestone"`
	Comments     gqlComments    `json:"comments"`
	ProjectCards struct {
		Nodes      []*scm.IssueProjectCard `json:"nodes"`
		TotalCount int                     `json:"totalCount"`
	} `json:"projectCards"`
	ReactionGroups []scm.IssueReactionGroup `json:"reactionGroups"`
	ClosedBy       struct {
		Nodes []struct {
			ID         string `json:"id"`
			Number     int    `json:"number"`
			URL        string `json:"url"`
			Repository struct {
				ID    string             `json:"id"`
				Name  string             `json:"name"`
				Owner scm.RepositoryUser `json:"owner"`
			} `json:"repository"`
		} `json:"nodes"`
		PageInfo gqlPageInfo `json:"pageInfo"`
	} `json:"closedByPullRequestsReferences"`
	IssueType        *scm.IssueType            `json:"issueType"`
	Parent           *gqlIssueLink             `json:"parent"`
	SubIssues        gqlIssueLinks             `json:"subIssues"`
	SubIssuesSummary scm.IssueSubIssuesSummary `json:"subIssuesSummary"`
	BlockedBy        gqlIssueLinks             `json:"blockedBy"`
	Blocking         gqlIssueLinks             `json:"blocking"`
}

type gqlActor struct {
	Typename string `json:"__typename"`
	Login    string `json:"login"`
	ID       string `json:"id"`
	Name     string `json:"name"`
}

type gqlPageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

type gqlComments struct {
	Nodes []struct {
		ID                  string                   `json:"id"`
		Author              *gqlActor                `json:"author"`
		AuthorAssociation   string                   `json:"authorAssociation"`
		Body                string                   `json:"body"`
		CreatedAt           time.Time                `json:"createdAt"`
		IncludesCreatedEdit bool                     `json:"includesCreatedEdit"`
		IsMinimized         bool                     `json:"isMinimized"`
		MinimizedReason     string                   `json:"minimizedReason"`
		ReactionGroups      []scm.IssueReactionGroup `json:"reactionGroups"`
		URL                 string                   `json:"url"`
		ViewerDidAuthor     bool                     `json:"viewerDidAuthor"`
	} `json:"nodes"`
	PageInfo   gqlPageInfo `json:"pageInfo"`
	TotalCount int         `json:"totalCount"`
}

func (c gqlComments) comments() scm.IssueComments {
	out := make(scm.IssueComments, 0, len(c.Nodes))
	for _, n := range c.Nodes {
		comment := scm.IssueComment{
			ID: n.ID, AuthorAssociation: n.AuthorAssociation, Body: n.Body, CreatedAt: n.CreatedAt,
			IncludesCreatedEdit: n.IncludesCreatedEdit, IsMinimized: n.IsMinimized, MinimizedReason: n.MinimizedReason,
			ReactionGroups: reactionGroups(n.ReactionGroups), URL: n.URL, ViewerDidAuthor: n.ViewerDidAuthor,
		}
		if n.Author != nil {
			comment.Author.Login = n.Author.Login
		} else {
			comment.Author.Login = "ghost"
		}
		out = append(out, comment)
	}
	return out
}

type gqlIssueLink struct {
	ID         string `json:"id"`
	Number     int    `json:"number"`
	Title      string `json:"title"`
	URL        string `json:"url"`
	State      string `json:"state"`
	Repository struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
}

func (l gqlIssueLink) link() scm.IssueLink {
	return scm.IssueLink{ID: l.ID, Number: l.Number, Title: l.Title, URL: l.URL, State: l.State, Repository: l.Repository.NameWithOwner}
}

type gqlIssueLinks struct {
	Nodes      []gqlIssueLink `json:"nodes"`
	TotalCount int            `json:"totalCount"`
}

func (l gqlIssueLinks) links() scm.IssueLinks {
	out := scm.IssueLinks{Nodes: make([]scm.IssueLink, 0, len(l.Nodes)), TotalCount: l.TotalCount}
	for _, n := range l.Nodes {
		out.Nodes = append(out.Nodes, n.link())
	}
	return out
}

func reactionGroups(groups []scm.IssueReactionGroup) scm.IssueReactionGroups {
	if groups == nil {
		return scm.IssueReactionGroups{}
	}
	return scm.IssueReactionGroups(groups)
}

// issue converts the wire shape. Lists are never nil, so requested fields
// export as [] rather than null.
func (g *gqlIssue) issue() scm.Issue {
	out := scm.Issue{
		ID: g.ID, Number: g.Number, Title: g.Title, Body: g.Body, State: g.State, StateReason: g.StateReason,
		Closed: g.Closed, URL: g.URL, IsPinned: g.IsPinned, CreatedAt: g.CreatedAt, UpdatedAt: g.UpdatedAt,
		ClosedAt: g.ClosedAt, Milestone: g.Milestone, IssueType: g.IssueType, SubIssuesSummary: g.SubIssuesSummary,
		Assignees: make([]scm.IssueUser, 0, len(g.Assignees.Nodes)), Labels: make([]scm.Label, 0, len(g.Labels.Nodes)),
		Comments: g.Comments.comments(), ReactionGroups: reactionGroups(g.ReactionGroups),
		ProjectCards: []scm.IssueProjectCard{}, ProjectItems: []scm.IssueProjectItem{},
		ClosedByPullRequestsReferences: make([]scm.IssueClosingPullRequest, 0, len(g.ClosedBy.Nodes)),
		SubIssues:                      g.SubIssues.links(), BlockedBy: g.BlockedBy.links(), Blocking: g.Blocking.links(),
		IsPullRequest: g.Typename == "PullRequest", CommentCount: g.Comments.TotalCount,
		AssigneeCount: g.Assignees.TotalCount,
	}
	if g.Author != nil {
		out.Author = scm.IssueAuthor{ID: g.Author.ID, Login: g.Author.Login, Name: g.Author.Name}
	} else {
		out.Author = scm.IssueAuthor{ID: "", Login: "ghost"}
	}
	for _, card := range g.ProjectCards.Nodes {
		// Classic project cards appear only where the host still selects
		// them; nil entries are cards the token cannot read.
		if card != nil {
			out.ProjectCards = append(out.ProjectCards, *card)
		}
	}
	out.ProjectCount = g.ProjectCards.TotalCount
	out.Assignees = append(out.Assignees, g.Assignees.Nodes...)
	out.Labels = append(out.Labels, g.Labels.Nodes...)
	for _, n := range g.ClosedBy.Nodes {
		out.ClosedByPullRequestsReferences = append(out.ClosedByPullRequestsReferences, scm.IssueClosingPullRequest{
			ID: n.ID, Number: n.Number, URL: n.URL,
			Repository: scm.IssueRepository{ID: n.Repository.ID, Name: n.Repository.Name, Owner: n.Repository.Owner},
		})
	}
	if g.Parent != nil {
		parent := g.Parent.link()
		out.Parent = &parent
	}
	return out
}

func issuesDisabled(repo string) error {
	return fmt.Errorf("the '%s' repository has disabled issues", repo)
}

// dotcom reports whether the provider serves github.com or a GHE.com
// tenant, where issue dependencies are available.
func (p *Provider) dotcom() bool {
	host := p.forge.webHost
	return host == "github.com" || strings.HasSuffix(host, ".ghe.com")
}

// expandIssueFields resolves the default view fields.
func (p *Provider) expandIssueFields(fields []string) []string {
	if len(fields) > 0 {
		return fields
	}
	out := slices.Clone(issueViewFields)
	if p.dotcom() {
		out = append(out, "blockedBy", "blocking")
	}
	return out
}

// Issue implements scm.IssueTracker with gh's IssueByNumber query.
func (p *Provider) Issue(ctx context.Context, repo string, number int, fields []string) (*scm.Issue, error) {
	owner, name, err := splitRepo(repo)
	if err != nil {
		return nil, err
	}
	if number <= 0 {
		return nil, errors.New("issue number must be positive")
	}
	fields = p.expandIssueFields(fields)
	lookup := append([]string{"id", "number"}, fields...)
	query := fmt.Sprintf(`query IssueByNumber($owner: String!, $repo: String!, $number: Int!) {
	repository(owner: $owner, name: $repo) {
		hasIssuesEnabled
		issue: issueOrPullRequest(number: $number) {
			__typename
			...on Issue{%s}
			...on PullRequest{%s}
		}
	}
}`, issueSelection(lookup, false), issueSelection(lookup, true))
	var response struct {
		Repository *struct {
			HasIssuesEnabled bool      `json:"hasIssuesEnabled"`
			Issue            *gqlIssue `json:"issue"`
		} `json:"repository"`
	}
	err = p.graphQL(ctx, query, map[string]any{"owner": owner, "repo": name, "number": number}, &response)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) && response.Repository != nil && !response.Repository.HasIssuesEnabled {
			return nil, issuesDisabled(repo)
		}
		return nil, err
	}
	if response.Repository == nil || response.Repository.Issue == nil {
		return nil, fmt.Errorf("issue was not found but GraphQL reported no error: %w", fs.ErrNotExist)
	}
	wire := response.Repository.Issue
	if slices.Contains(fields, "comments") && wire.Comments.PageInfo.HasNextPage {
		if err := p.moreIssueComments(ctx, wire); err != nil {
			return nil, err
		}
	}
	if slices.Contains(fields, "closedByPullRequestsReferences") && wire.ClosedBy.PageInfo.HasNextPage {
		if err := p.moreClosingPullRequests(ctx, wire); err != nil {
			return nil, err
		}
	}
	issue := wire.issue()
	if slices.Contains(fields, "projectItems") && !issue.IsPullRequest {
		items, total, err := p.issueProjectItems(ctx, owner, name, number)
		if err != nil {
			return nil, err
		}
		issue.ProjectItems = items
		issue.ProjectCount += total
	}
	return &issue, nil
}

// moreIssueComments fetches comments after the first page, as gh's
// CommentsForIssue query does.
func (p *Provider) moreIssueComments(ctx context.Context, wire *gqlIssue) error {
	const query = `query CommentsForIssue($id: ID!, $endCursor: String) {
	node(id: $id) {
		...on Issue{comments(first: 100, after: $endCursor){nodes{id,author{login,...on User{id,name}},authorAssociation,body,createdAt,includesCreatedEdit,isMinimized,minimizedReason,reactionGroups{content,users{totalCount}},url,viewerDidAuthor},pageInfo{hasNextPage,endCursor},totalCount}}
		...on PullRequest{comments(first: 100, after: $endCursor){nodes{id,author{login,...on User{id,name}},authorAssociation,body,createdAt,includesCreatedEdit,isMinimized,minimizedReason,reactionGroups{content,users{totalCount}},url,viewerDidAuthor},pageInfo{hasNextPage,endCursor},totalCount}}
	}
}`
	cursor := wire.Comments.PageInfo.EndCursor
	for page := 0; page < maxIssuePages; page++ {
		var response struct {
			Node struct {
				Comments gqlComments `json:"comments"`
			} `json:"node"`
		}
		if err := p.graphQL(ctx, query, map[string]any{"id": wire.ID, "endCursor": cursor}, &response); err != nil {
			return err
		}
		wire.Comments.Nodes = append(wire.Comments.Nodes, response.Node.Comments.Nodes...)
		if !response.Node.Comments.PageInfo.HasNextPage {
			break
		}
		cursor = response.Node.Comments.PageInfo.EndCursor
	}
	wire.Comments.PageInfo.HasNextPage = false
	return nil
}

func (p *Provider) moreClosingPullRequests(ctx context.Context, wire *gqlIssue) error {
	const query = `query closedByPullRequestsReferences($id: ID!, $endCursor: String) {
	node(id: $id) {
		...on Issue{closedByPullRequestsReferences(first: 100, after: $endCursor){nodes{id,number,url,repository{id,name,owner{id,login}}},pageInfo{hasNextPage,endCursor}}}
	}
}`
	cursor := wire.ClosedBy.PageInfo.EndCursor
	for page := 0; page < maxIssuePages; page++ {
		var response struct {
			Node gqlIssue `json:"node"`
		}
		if err := p.graphQL(ctx, query, map[string]any{"id": wire.ID, "endCursor": cursor}, &response); err != nil {
			return err
		}
		wire.ClosedBy.Nodes = append(wire.ClosedBy.Nodes, response.Node.ClosedBy.Nodes...)
		if !response.Node.ClosedBy.PageInfo.HasNextPage {
			break
		}
		cursor = response.Node.ClosedBy.PageInfo.EndCursor
	}
	return nil
}

// projectsIgnorable matches the errors gh ignores when it cannot read
// Projects, such as a token without the read:project scope.
func projectsIgnorable(err error) bool {
	msg := err.Error()
	for _, s := range []string{"required scopes", "read:project", "Field 'projectItems' doesn't exist",
		"Resource not accessible by integration", "INSUFFICIENT_SCOPES"} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

// issueProjectItems fetches Projects items as gh's IssueProjectItems query
// does; a token that cannot read Projects yields none.
func (p *Provider) issueProjectItems(ctx context.Context, owner, name string, number int) ([]scm.IssueProjectItem, int, error) {
	const query = `query IssueProjectItems($owner: String!, $name: String!, $number: Int!, $endCursor: String) {
	repository(owner: $owner, name: $name) {
		issue(number: $number) {
			projectItems(first: 100, after: $endCursor) {
				totalCount
				nodes{id,project{id,title},status:fieldValueByName(name: "Status"){...on ProjectV2ItemFieldSingleSelectValue{optionId,name}}}
				pageInfo{hasNextPage,endCursor}
			}
		}
	}
}`
	items := []scm.IssueProjectItem{}
	total := 0
	variables := map[string]any{"owner": owner, "name": name, "number": number, "endCursor": nil}
	for page := 0; page < maxIssuePages; page++ {
		var response struct {
			Repository struct {
				Issue struct {
					ProjectItems struct {
						TotalCount int `json:"totalCount"`
						Nodes      []*struct {
							Project struct {
								Title string `json:"title"`
							} `json:"project"`
							Status *scm.IssueProjectStatus `json:"status"`
						} `json:"nodes"`
						PageInfo gqlPageInfo `json:"pageInfo"`
					} `json:"projectItems"`
				} `json:"issue"`
			} `json:"repository"`
		}
		if err := p.graphQL(ctx, query, variables, &response); err != nil {
			if projectsIgnorable(err) {
				return []scm.IssueProjectItem{}, 0, nil
			}
			return nil, 0, err
		}
		connection := response.Repository.Issue.ProjectItems
		total = connection.TotalCount
		for _, n := range connection.Nodes {
			if n == nil {
				continue
			}
			item := scm.IssueProjectItem{Title: n.Project.Title}
			if n.Status != nil {
				item.Status = *n.Status
			}
			items = append(items, item)
		}
		if !connection.PageInfo.HasNextPage {
			break
		}
		variables["endCursor"] = connection.PageInfo.EndCursor
	}
	return items, total, nil
}

// projectItemsFor fills ProjectItems of listed issues when requested.
func (p *Provider) projectItemsFor(ctx context.Context, owner, name string, issues []scm.Issue, fields []string) error {
	if !slices.Contains(fields, "projectItems") {
		return nil
	}
	for i := range issues {
		items, total, err := p.issueProjectItems(ctx, owner, name, issues[i].Number)
		if err != nil {
			return err
		}
		issues[i].ProjectItems = items
		issues[i].ProjectCount += total
	}
	return nil
}

var pullRequestQualifier = regexp.MustCompile(`(?i)\b(?:is|type):(?:pr|pull-?request)\b`)

// ListIssues implements scm.IssueTracker. Like gh, it lists through the
// repository's issues connection unless a search, labels, milestone or
// type need the search API.
func (p *Provider) ListIssues(ctx context.Context, repo string, opts scm.IssueListOptions) (*scm.IssueList, error) {
	owner, name, err := splitRepo(repo)
	if err != nil {
		return nil, err
	}
	if opts.Limit <= 0 {
		return nil, fmt.Errorf("invalid limit: %v", opts.Limit)
	}
	fields := opts.Fields
	if len(fields) == 0 {
		fields = []string{"number", "title", "url", "state", "updatedAt", "labels", "stateReason"}
	}
	fields = append([]string{"number"}, fields...)
	var list *scm.IssueList
	if opts.Since.IsZero() && (opts.Search != "" || len(opts.Labels) > 0 || opts.Milestone != "") {
		list, err = p.searchIssues(ctx, owner, name, opts, fields)
	} else {
		list, err = p.listIssues(ctx, owner, name, opts, fields)
	}
	if err != nil {
		return nil, err
	}
	if err := p.projectItemsFor(ctx, owner, name, list.Issues, fields); err != nil {
		return nil, err
	}
	return list, nil
}

func (p *Provider) listIssues(ctx context.Context, owner, name string, opts scm.IssueListOptions, fields []string) (*scm.IssueList, error) {
	var states []string
	switch opts.State {
	case "open", "":
		states = []string{"OPEN"}
	case "closed":
		states = []string{"CLOSED"}
	case "all":
		states = []string{"OPEN", "CLOSED"}
	default:
		return nil, fmt.Errorf("invalid state: %s", opts.State)
	}
	query := `query IssueList($owner: String!, $repo: String!, $limit: Int, $endCursor: String, $states: [IssueState!] = OPEN, $assignee: String, $author: String, $mention: String, $since: DateTime) {
	repository(owner: $owner, name: $repo) {
		hasIssuesEnabled
		issues(first: $limit, after: $endCursor, orderBy: {field: CREATED_AT, direction: DESC}, states: $states, filterBy: {assignee: $assignee, createdBy: $author, mentioned: $mention, since: $since}) {
			totalCount
			nodes {
				...issue
			}
			pageInfo {
				hasNextPage
				endCursor
			}
		}
	}
}
` + fmt.Sprintf("fragment issue on Issue {%s}", issueSelection(fields, false))
	variables := map[string]any{"owner": owner, "repo": name, "states": states}
	for key, value := range map[string]string{"assignee": opts.Assignee, "author": opts.Author, "mention": opts.Mention} {
		if value != "" {
			variables[key] = value
		}
	}
	if !opts.Since.IsZero() {
		variables["since"] = opts.Since.UTC().Format(time.RFC3339)
	}
	out := &scm.IssueList{}
	pageLimit := min(opts.Limit, 100)
	for page := 0; ; page++ {
		variables["limit"] = pageLimit
		var response struct {
			Repository *struct {
				HasIssuesEnabled bool `json:"hasIssuesEnabled"`
				Issues           struct {
					TotalCount int         `json:"totalCount"`
					Nodes      []gqlIssue  `json:"nodes"`
					PageInfo   gqlPageInfo `json:"pageInfo"`
				} `json:"issues"`
			} `json:"repository"`
		}
		if err := p.graphQL(ctx, query, variables, &response); err != nil {
			return nil, err
		}
		if response.Repository == nil {
			return nil, fmt.Errorf("could not resolve repository %s/%s: %w", owner, name, fs.ErrNotExist)
		}
		if !response.Repository.HasIssuesEnabled {
			return nil, issuesDisabled(owner + "/" + name)
		}
		connection := response.Repository.Issues
		out.TotalCount = connection.TotalCount
		for i := range connection.Nodes {
			issue := connection.Nodes[i].issue()
			if !opts.Since.IsZero() && issue.CreatedAt.Before(opts.Since) {
				// Newest first: the rest are older still.
				return out, nil
			}
			out.Issues = append(out.Issues, issue)
			if len(out.Issues) == opts.Limit {
				return out, nil
			}
		}
		if !connection.PageInfo.HasNextPage || len(connection.Nodes) == 0 {
			return out, nil
		}
		variables["endCursor"] = connection.PageInfo.EndCursor
		pageLimit = min(pageLimit, opts.Limit-len(out.Issues))
	}
}

func (p *Provider) searchIssues(ctx context.Context, owner, name string, opts scm.IssueListOptions, fields []string) (*scm.IssueList, error) {
	if pullRequestQualifier.MatchString(opts.Search) {
		return nil, errors.New("cannot use pull request search qualifiers with `gh issue list`; use `gh pr list` instead")
	}
	if number, err := strconv.ParseInt(opts.Milestone, 10, 32); err == nil {
		title, err := p.milestoneTitle(ctx, owner, name, int(number))
		if err != nil {
			return nil, err
		}
		opts.Milestone = title
	}
	search, err := IssueSearchQuery(owner+"/"+name, opts)
	if err != nil {
		return nil, err
	}
	query := `query IssueSearch($repo: String!, $owner: String!, $type: SearchType!, $limit: Int, $after: String, $query: String!) {
	repository(name: $repo, owner: $owner) {
		hasIssuesEnabled
	}
	search(type: $type, last: $limit, after: $after, query: $query) {
		issueCount
		nodes { ...issue }
		pageInfo {
			hasNextPage
			endCursor
		}
	}
}
` + fmt.Sprintf("fragment issue on Issue {%s,searchRepository:repository{nameWithOwner}}", issueSelection(fields, false))
	perPage := min(opts.Limit, 100)
	variables := map[string]any{"owner": owner, "repo": name, "limit": perPage, "type": "ISSUE", "query": search}
	out := &scm.IssueList{SearchCapped: opts.Limit > 1000}
	for page := 0; ; page++ {
		var response struct {
			Repository *struct {
				HasIssuesEnabled bool `json:"hasIssuesEnabled"`
			} `json:"repository"`
			Search struct {
				IssueCount int         `json:"issueCount"`
				Nodes      []gqlIssue  `json:"nodes"`
				PageInfo   gqlPageInfo `json:"pageInfo"`
			} `json:"search"`
		}
		if err := p.graphQL(ctx, query, variables, &response); err != nil {
			return nil, err
		}
		if response.Repository == nil {
			return nil, fmt.Errorf("could not resolve repository %s/%s: %w", owner, name, fs.ErrNotExist)
		}
		if !response.Repository.HasIssuesEnabled {
			return nil, issuesDisabled(owner + "/" + name)
		}
		out.TotalCount = response.Search.IssueCount
		for i := range response.Search.Nodes {
			node := &response.Search.Nodes[i]
			if node.Number == 0 {
				continue // a pull request: the fragment selects nothing
			}
			// Whatever the query matched, return nothing outside the
			// authorized repository.
			if node.SearchRepository == nil || !strings.EqualFold(node.SearchRepository.NameWithOwner, owner+"/"+name) {
				continue
			}
			out.Issues = append(out.Issues, node.issue())
			if len(out.Issues) == opts.Limit {
				return out, nil
			}
		}
		if !response.Search.PageInfo.HasNextPage || len(response.Search.Nodes) == 0 {
			return out, nil
		}
		variables["after"] = response.Search.PageInfo.EndCursor
	}
}

// IssueSearchQuery builds the issue search for repo the way gh's
// SearchQueryBuild does with advanced issue search syntax: the user's
// keywords grouped in parentheses, followed by the qualifiers, including
// repo:OWNER/NAME and type:issue. The keywords must not contain repository
// scope qualifiers (the gh command rejects them) and must have balanced
// quotes and parentheses, so they cannot close the group and OR their way
// out of the repository scope.
func IssueSearchQuery(repo string, opts scm.IssueListOptions) (string, error) {
	if err := checkSearchGrouping(opts.Search); err != nil {
		return "", err
	}
	state := strings.ToLower(opts.State)
	if state == "open" && searchHasStateClause(opts.Search) {
		state = ""
	}
	qualifiers := map[string][]string{"repo": {repo}, "type": {"issue"}}
	add := func(key, value string) {
		if value != "" {
			qualifiers[key] = append(qualifiers[key], value)
		}
	}
	add("assignee", opts.Assignee)
	add("author", opts.Author)
	add("mentions", opts.Mention)
	add("milestone", opts.Milestone)
	if state == "open" || state == "closed" {
		add("state", state)
	}
	for _, label := range opts.Labels {
		add("label", label)
	}
	keys := make([]string, 0, len(qualifiers))
	for key := range qualifiers {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	var parts []string
	for _, key := range keys {
		values := make([]string, 0, len(qualifiers[key]))
		for _, v := range qualifiers[key] {
			quoted, err := searchQuote(v)
			if err != nil {
				return "", fmt.Errorf("invalid %s %q: %w", key, v, err)
			}
			values = append(values, key+":"+quoted)
		}
		slices.Sort(values)
		parts = append(parts, values...)
	}
	result := strings.Join(parts, " ")
	if keywords := strings.TrimSpace(opts.Search); keywords != "" {
		result = "( " + keywords + " ) " + result
	}
	return result, nil
}

// searchQuote quotes a qualifier value unless it is a plain word, so a
// value such as a label cannot add search syntax (parentheses, OR, more
// qualifiers). Search has no reliable escape for a double quote, so values
// with one, with a backslash (which could escape the closing quote and let
// the value swallow the next qualifier) or with control characters are
// refused, as pull request search refuses them.
func searchQuote(s string) (string, error) {
	plain := s != ""
	for _, r := range s {
		switch {
		case r == '"' || r == '\\' || r < 0x20 || r == 0x7f:
			return "", errors.New("search values may not contain double quotes, backslashes or control characters")
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', strings.ContainsRune("-_./@[]", r):
		default:
			plain = false
		}
	}
	if plain {
		return s, nil
	}
	return `"` + s + `"`, nil
}

// checkSearchGrouping rejects search text whose double quotes or
// parentheses do not balance, or that escapes a quote.
func checkSearchGrouping(s string) error {
	depth := 0
	quoted := false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\' && i+1 < len(s) && s[i+1] == '"':
			return errors.New("search query may not escape quotes")
		case c == '"':
			quoted = !quoted
		case quoted:
		case c == '(':
			depth++
		case c == ')':
			depth--
			if depth < 0 {
				return errors.New("search query has unbalanced parentheses")
			}
		}
	}
	if quoted {
		return errors.New("search query has an unterminated quote")
	}
	if depth != 0 {
		return errors.New("search query has unbalanced parentheses")
	}
	return nil
}

// searchHasStateClause ports gh's QueryHasStateClause.
func searchHasStateClause(search string) bool {
	for _, arg := range strings.Fields(search) {
		if arg == "is:closed" || arg == "is:merged" || arg == "state:closed" || arg == "state:merged" ||
			strings.HasPrefix(arg, "merged:") || strings.HasPrefix(arg, "closed:") {
			return true
		}
	}
	return false
}

func (p *Provider) milestoneTitle(ctx context.Context, owner, name string, number int) (string, error) {
	const query = `query RepositoryMilestoneByNumber($owner: String!, $name: String!, $number: Int!) {
	repository(owner: $owner, name: $name) {
		milestone(number: $number) {id,title,number}
	}
}`
	var response struct {
		Repository struct {
			Milestone *struct {
				Title string `json:"title"`
			} `json:"milestone"`
		} `json:"repository"`
	}
	if err := p.graphQL(ctx, query, map[string]any{"owner": owner, "name": name, "number": number}, &response); err != nil {
		return "", err
	}
	if response.Repository.Milestone == nil {
		return "", fmt.Errorf("no milestone found with number '%d'", number)
	}
	return response.Repository.Milestone.Title, nil
}

// restIssue is the REST representation of an issue.
type restIssue struct {
	ID          int64    `json:"id"`
	NodeID      string   `json:"node_id"`
	Number      int      `json:"number"`
	Title       string   `json:"title"`
	Body        string   `json:"body"`
	State       string   `json:"state"`
	StateReason string   `json:"state_reason"`
	HTMLURL     string   `json:"html_url"`
	User        restUser `json:"user"`
	Labels      []struct {
		NodeID      string `json:"node_id"`
		Name        string `json:"name"`
		Description string `json:"description"`
		Color       string `json:"color"`
	} `json:"labels"`
	Assignees []restUser `json:"assignees"`
	Milestone *struct {
		Number      int        `json:"number"`
		Title       string     `json:"title"`
		Description string     `json:"description"`
		DueOn       *time.Time `json:"due_on"`
	} `json:"milestone"`
	Comments  int        `json:"comments"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	ClosedAt  *time.Time `json:"closed_at"`
}

func (r restIssue) issue() scm.Issue {
	out := scm.Issue{
		ID: r.NodeID, Number: r.Number, Title: r.Title, Body: r.Body, State: strings.ToUpper(r.State),
		StateReason: strings.ToUpper(r.StateReason), Closed: r.State == "closed", URL: r.HTMLURL,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, ClosedAt: r.ClosedAt, CommentCount: r.Comments,
		Assignees: []scm.IssueUser{}, Labels: []scm.Label{},
	}
	if r.User.Type == "User" {
		out.Author = scm.IssueAuthor{ID: r.User.NodeID, Login: r.User.Login, Name: r.User.Name}
	} else {
		out.Author = scm.IssueAuthor{Login: strings.TrimSuffix(r.User.Login, "[bot]")}
	}
	for _, a := range r.Assignees {
		out.Assignees = append(out.Assignees, scm.IssueUser{ID: a.NodeID, Login: a.Login, Name: a.Name, DatabaseID: a.ID})
	}
	for _, l := range r.Labels {
		out.Labels = append(out.Labels, scm.Label{ID: l.NodeID, Name: l.Name, Description: l.Description, Color: l.Color})
	}
	if m := r.Milestone; m != nil {
		out.Milestone = &scm.Milestone{Number: m.Number, Title: m.Title, Description: m.Description, DueOn: m.DueOn}
	}
	return out
}

// CreateIssue implements scm.IssueTracker with the REST issues endpoint,
// after checking labels, assignees and the milestone as gh does.
func (p *Provider) CreateIssue(ctx context.Context, repo string, in scm.IssueCreate) (*scm.Issue, error) {
	endpoint, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Title) == "" {
		return nil, errors.New("title can't be blank")
	}
	body := map[string]any{"title": in.Title, "body": in.Body}
	if len(in.Assignees) > 0 {
		var logins []string
		for _, login := range in.Assignees {
			if err := p.checkAssignable(ctx, endpoint, login); err != nil {
				return nil, fmt.Errorf("could not assign user: %w", err)
			}
			if !slices.Contains(logins, login) {
				logins = append(logins, login)
			}
		}
		body["assignees"] = logins
	}
	if len(in.Labels) > 0 {
		names, err := p.resolveLabels(ctx, endpoint, in.Labels)
		if err != nil {
			return nil, fmt.Errorf("could not add label: %w", err)
		}
		body["labels"] = names
	}
	if in.Milestone != "" {
		number, err := p.milestoneNumber(ctx, endpoint, in.Milestone)
		if err != nil {
			return nil, fmt.Errorf("could not add to milestone '%s': %w", in.Milestone, err)
		}
		body["milestone"] = number
	}
	var created restIssue
	if _, err := p.api(ctx, http.MethodPost, endpoint+"/issues", nil, body, &created); err != nil {
		var status *scm.HTTPError
		if errors.As(err, &status) && status.StatusCode == http.StatusGone {
			return nil, issuesDisabled(repo)
		}
		return nil, err
	}
	issue := created.issue()
	return &issue, nil
}

func validLogin(login string) bool {
	if login == "" || len(login) > 100 {
		return false
	}
	for _, c := range strings.TrimSuffix(login, "[bot]") {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func (p *Provider) checkAssignable(ctx context.Context, endpoint, login string) error {
	if !validLogin(login) {
		return fmt.Errorf("'%s' not found", login)
	}
	if _, err := p.api(ctx, http.MethodGet, endpoint+rest.Path("assignees", login), nil, nil, nil); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("'%s' not found", login)
		}
		return err
	}
	return nil
}

// resolveLabels maps label names, case-insensitively, to the repository's
// labels, as gh does.
func (p *Provider) resolveLabels(ctx context.Context, endpoint string, names []string) ([]string, error) {
	var existing []string
	query := url.Values{"per_page": {"100"}}
	for page := 1; page <= maxIssuePages; page++ {
		query.Set("page", strconv.Itoa(page))
		var batch []struct {
			Name string `json:"name"`
		}
		header, err := p.api(ctx, http.MethodGet, endpoint+"/labels", query, nil, &batch)
		if err != nil {
			return nil, err
		}
		for _, l := range batch {
			existing = append(existing, l.Name)
		}
		if !hasNext(header) || len(batch) == 0 {
			break
		}
	}
	var out []string
	for _, name := range names {
		i := slices.IndexFunc(existing, func(e string) bool { return strings.EqualFold(e, name) })
		if i < 0 {
			return nil, fmt.Errorf("'%s' not found", name)
		}
		if !slices.Contains(out, existing[i]) {
			out = append(out, existing[i])
		}
	}
	return out, nil
}

// milestoneNumber finds an open milestone by title, as gh does.
func (p *Provider) milestoneNumber(ctx context.Context, endpoint, title string) (int, error) {
	query := url.Values{"per_page": {"100"}, "state": {"open"}}
	for page := 1; page <= maxIssuePages; page++ {
		query.Set("page", strconv.Itoa(page))
		var batch []struct {
			Number int    `json:"number"`
			Title  string `json:"title"`
		}
		header, err := p.api(ctx, http.MethodGet, endpoint+"/milestones", query, nil, &batch)
		if err != nil {
			return 0, err
		}
		for _, m := range batch {
			if strings.EqualFold(m.Title, title) {
				return m.Number, nil
			}
		}
		if !hasNext(header) || len(batch) == 0 {
			break
		}
	}
	return 0, fmt.Errorf("'%s' not found", title)
}

// SetIssueState implements scm.IssueTracker. Issues change state with gh's
// closeIssue and reopenIssue mutations (closeIssue carries the reason and
// duplicate); pull requests through the REST issues endpoint.
func (p *Provider) SetIssueState(ctx context.Context, repo string, number int, in scm.IssueStateChange) error {
	endpoint, err := repoPath(repo)
	if err != nil {
		return err
	}
	if in.State != "OPEN" && in.State != "CLOSED" {
		return fmt.Errorf("invalid issue state %q", in.State)
	}
	if in.ID == "" {
		issue, err := p.Issue(ctx, repo, number, []string{"id"})
		if err != nil {
			return err
		}
		in.ID, in.PullRequest = issue.ID, issue.IsPullRequest
	}
	if in.PullRequest {
		if in.DuplicateOf != "" {
			return errors.New("`--duplicate-of` is only supported for issues")
		}
		state := map[string]string{"OPEN": "open", "CLOSED": "closed"}[in.State]
		_, err := p.api(ctx, http.MethodPatch, endpoint+"/issues/"+strconv.Itoa(number), nil, map[string]string{"state": state}, nil)
		return err
	}
	if in.State == "OPEN" {
		const mutation = `mutation IssueReopen($input: ReopenIssueInput!) { reopenIssue(input: $input) { issue { id } } }`
		return p.graphQL(ctx, mutation, map[string]any{"input": map[string]any{"issueId": in.ID}}, nil)
	}
	input := map[string]any{"issueId": in.ID}
	switch in.Reason {
	case "":
	case "not planned":
		input["stateReason"] = "NOT_PLANNED"
	case "duplicate":
		input["stateReason"] = "DUPLICATE"
	default:
		input["stateReason"] = "COMPLETED"
	}
	if in.DuplicateOf != "" {
		input["duplicateIssueId"] = in.DuplicateOf
	}
	const mutation = `mutation IssueClose($input: CloseIssueInput!) { closeIssue(input: $input) { issue { id } } }`
	return p.graphQL(ctx, mutation, map[string]any{"input": input}, nil)
}
