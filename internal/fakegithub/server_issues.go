package fakegithub

import (
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Owner: group G3 (issues). Issue model, the GraphQL operations gh's issue
// commands use (IssueList, IssueSearch, IssueByNumber, CommentsForIssue,
// IssueProjectItems, RepositoryMilestoneByNumber, IssueClose, IssueReopen)
// and the REST endpoints for creating issues and checking their metadata.

// Issue is an issue.
type Issue struct {
	Number      int
	Title, Body string
	Author      string
	State       string // OPEN or CLOSED
	StateReason string
	Labels      []string
	Assignees   []string
	Milestone   string
	Pinned      bool
	CreatedAt   time.Time
	UpdatedAt   time.Time
	ClosedAt    *time.Time

	// Reactions counts reactions by content, such as THUMBS_UP.
	Reactions map[string]int
	// Type is the issue type's name, if any.
	Type string
	// Parent, SubIssues, BlockedBy and Blocking are issue numbers in the
	// same repository.
	Parent              int
	SubIssues           []int
	BlockedBy, Blocking []int
	// ClosedBy lists pull request numbers that close the issue.
	ClosedBy []int
	// Projects are Projects items: project title and Status option.
	Projects []IssueProject
	// DuplicateOf is the node ID given when the issue was closed as a
	// duplicate.
	DuplicateOf string
}

// IssueProject is a Projects item of an issue.
type IssueProject struct {
	Title, Status string
}

// NodeID returns a GraphQL node ID.
func (i *Issue) NodeID(repo *Repo) string { return fmt.Sprintf("I_%d_%d", repo.ID, i.Number) }

// IssueSettings are per-repository issue settings and metadata.
type IssueSettings struct {
	// Disabled turns issues off for the repository.
	Disabled bool
	// Labels and Milestones exist in the repository.
	Labels     []*IssueLabel
	Milestones []*IssueMilestone
	// Unassignable lists logins that cannot be assigned. Every other known
	// account can.
	Unassignable []string
	// ProjectsScopeMissing makes Projects queries fail as for a token
	// without the read:project scope.
	ProjectsScopeMissing bool
}

// IssueLabel is a repository label.
type IssueLabel struct {
	Name, Description, Color string
}

// IssueMilestone is a repository milestone.
type IssueMilestone struct {
	Number      int
	Title       string
	Description string
	State       string // OPEN or CLOSED
	DueOn       *time.Time
}

// CommentExtra holds comment attributes the shared model lacks.
type CommentExtra struct {
	Edited          bool
	MinimizedReason string
	Reactions       map[string]int
}

var (
	issueSettings sync.Map // *Repo -> *IssueSettings
	commentExtras sync.Map // *Comment -> *CommentExtra
)

// IssueSettings returns repo's issue settings. Change them before requests
// start or with the lock held.
func (s *Server) IssueSettings(repo *Repo) *IssueSettings {
	v, _ := issueSettings.LoadOrStore(repo, &IssueSettings{})
	return v.(*IssueSettings)
}

// CommentExtra returns the extra attributes of a comment.
func (s *Server) CommentExtra(c *Comment) *CommentExtra {
	v, _ := commentExtras.LoadOrStore(c, &CommentExtra{})
	return v.(*CommentExtra)
}

// AddLabel adds a repository label.
func (s *Server) AddLabel(repo *Repo, name, description, color string) *IssueLabel {
	l := &IssueLabel{Name: name, Description: description, Color: color}
	settings := s.IssueSettings(repo)
	settings.Labels = append(settings.Labels, l)
	return l
}

// AddMilestone adds an open milestone.
func (s *Server) AddMilestone(repo *Repo, title string) *IssueMilestone {
	settings := s.IssueSettings(repo)
	m := &IssueMilestone{Number: len(settings.Milestones) + 1, Title: title, State: "OPEN"}
	settings.Milestones = append(settings.Milestones, m)
	return m
}

// AddIssue adds an open issue. Call before requests start or with the lock
// held.
func (s *Server) AddIssue(repo *Repo, title, body string) *Issue {
	now := s.Tick()
	i := &Issue{Number: repo.NextNumber(), Title: title, Body: body, Author: s.Viewer, State: "OPEN", CreatedAt: now, UpdatedAt: now}
	repo.Issues[i.Number] = i
	return i
}

// IssueURL returns an issue's web URL.
func (s *Server) IssueURL(repo *Repo, i *Issue) string {
	return s.WebURL(fmt.Sprintf("%s/issues/%d", repo.FullName(), i.Number))
}

func (s *Server) issueLabel(repo *Repo, name string) *IssueLabel {
	for _, l := range s.IssueSettings(repo).Labels {
		if strings.EqualFold(l.Name, name) {
			return l
		}
	}
	return nil
}

func issueLabelNodeID(repo *Repo, name string) string {
	return fmt.Sprintf("LA_%d_%s", repo.ID, strings.ToLower(strings.ReplaceAll(name, " ", "_")))
}

// actorGraphQL renders author{login,...on User{id,name}}.
func (s *Server) issueActorGraphQL(login string) map[string]any {
	u := s.User(login)
	if u == nil {
		return map[string]any{"login": login}
	}
	if u.Type == "Bot" {
		return map[string]any{"login": strings.TrimSuffix(u.Login, "[bot]")}
	}
	return map[string]any{"login": u.Login, "id": u.NodeID(), "name": u.Name}
}

func issueReactionGroups(counts map[string]int) []map[string]any {
	out := []map[string]any{}
	for _, content := range []string{"THUMBS_UP", "THUMBS_DOWN", "LAUGH", "HOORAY", "CONFUSED", "HEART", "ROCKET", "EYES"} {
		out = append(out, map[string]any{"content": content, "users": map[string]any{"totalCount": counts[content]}})
	}
	return out
}

func (s *Server) issueCommentGraphQL(repo *Repo, number int, c *Comment) map[string]any {
	extra := s.CommentExtra(c)
	return map[string]any{
		"id": c.NodeID(), "author": s.issueActorGraphQL(c.Author), "authorAssociation": c.Association, "body": c.Body,
		"createdAt": Time(c.CreatedAt), "includesCreatedEdit": extra.Edited, "isMinimized": extra.MinimizedReason != "",
		"minimizedReason": extra.MinimizedReason, "reactionGroups": issueReactionGroups(extra.Reactions),
		"url": s.CommentURL(repo, number, c), "viewerDidAuthor": strings.EqualFold(c.Author, s.Viewer),
	}
}

// commentsGraphQL renders a comments connection: the first 100 after
// cursor, or the last one when last is set.
func (s *Server) issueCommentsGraphQL(repo *Repo, number int, after string, last bool) map[string]any {
	all := repo.Comments[number]
	start, _ := strconv.Atoi(after)
	if last {
		start = max(len(all)-1, 0)
	}
	start = min(start, len(all))
	end := min(start+100, len(all))
	nodes := []map[string]any{}
	for _, c := range all[start:end] {
		nodes = append(nodes, s.issueCommentGraphQL(repo, number, c))
	}
	return map[string]any{
		"nodes": nodes, "totalCount": len(all),
		"pageInfo": map[string]any{"hasNextPage": end < len(all), "endCursor": strconv.Itoa(end)},
	}
}

func (s *Server) issueLinkGraphQL(repo *Repo, number int) map[string]any {
	i := repo.Issues[number]
	if i == nil {
		return nil
	}
	return map[string]any{
		"id": i.NodeID(repo), "number": i.Number, "title": i.Title, "url": s.IssueURL(repo, i), "state": i.State,
		"repository": map[string]any{"nameWithOwner": repo.FullName()},
	}
}

func (s *Server) issueLinksGraphQL(repo *Repo, numbers []int) map[string]any {
	nodes := []map[string]any{}
	for _, n := range numbers {
		if link := s.issueLinkGraphQL(repo, n); link != nil {
			nodes = append(nodes, link)
		}
	}
	return map[string]any{"nodes": nodes, "totalCount": len(nodes)}
}

func (s *Server) issueUsersGraphQL(logins []string) map[string]any {
	nodes := []map[string]any{}
	for _, login := range logins {
		u := s.User(login)
		if u == nil {
			nodes = append(nodes, map[string]any{"id": "", "login": login, "name": "", "databaseId": 0})
			continue
		}
		nodes = append(nodes, map[string]any{"id": u.NodeID(), "login": u.Login, "name": u.Name, "databaseId": u.ID})
	}
	return map[string]any{"nodes": nodes, "totalCount": len(nodes)}
}

func (s *Server) issueLabelsGraphQL(repo *Repo, names []string) map[string]any {
	nodes := []map[string]any{}
	for _, name := range names {
		l := s.issueLabel(repo, name)
		if l == nil {
			l = &IssueLabel{Name: name, Color: "ededed"}
		}
		nodes = append(nodes, map[string]any{"id": issueLabelNodeID(repo, l.Name), "name": l.Name, "description": l.Description, "color": l.Color})
	}
	return map[string]any{"nodes": nodes, "totalCount": len(nodes)}
}

func (s *Server) issueMilestoneGraphQL(repo *Repo, title string) any {
	if title == "" {
		return nil
	}
	for _, m := range s.IssueSettings(repo).Milestones {
		if m.Title == title {
			return map[string]any{"number": m.Number, "title": m.Title, "description": m.Description, "dueOn": OptionalTime(m.DueOn)}
		}
	}
	return map[string]any{"number": 0, "title": title, "description": "", "dueOn": nil}
}

// IssueGraphQL renders an issue with every field gh's issue queries select.
// query decides between the comments(first: 100) and comments(last: 1)
// selections.
func (s *Server) IssueGraphQL(repo *Repo, i *Issue, query string) map[string]any {
	var stateReason any
	if i.StateReason != "" {
		stateReason = i.StateReason
	}
	var issueType any
	if i.Type != "" {
		issueType = map[string]any{"id": "IT_" + strings.ToLower(i.Type), "name": i.Type, "description": i.Type + " issues", "color": "d73a4a"}
	}
	var parent any
	if i.Parent != 0 {
		parent = s.issueLinkGraphQL(repo, i.Parent)
	}
	completed := 0
	for _, n := range i.SubIssues {
		if sub := repo.Issues[n]; sub != nil && sub.State == "CLOSED" {
			completed++
		}
	}
	percent := 0.0
	if len(i.SubIssues) > 0 {
		percent = float64(completed) * 100 / float64(len(i.SubIssues))
	}
	closedBy := []map[string]any{}
	owner := s.User(repo.Owner)
	for _, n := range i.ClosedBy {
		closedBy = append(closedBy, map[string]any{
			"id": fmt.Sprintf("PR_%d_%d", repo.ID, n), "number": n, "url": s.WebURL(fmt.Sprintf("%s/pull/%d", repo.FullName(), n)),
			"repository": map[string]any{"id": repo.NodeID(), "name": repo.Name, "owner": map[string]any{"id": owner.NodeID(), "login": owner.Login}},
		})
	}
	return map[string]any{
		"__typename": "Issue", "id": i.NodeID(repo), "number": i.Number, "title": i.Title, "body": i.Body,
		"state": i.State, "stateReason": stateReason, "closed": i.State == "CLOSED", "url": s.IssueURL(repo, i),
		"isPinned": i.Pinned, "createdAt": Time(i.CreatedAt), "updatedAt": Time(i.UpdatedAt), "closedAt": OptionalTime(i.ClosedAt),
		"author": s.issueActorGraphQL(i.Author), "assignees": s.issueUsersGraphQL(i.Assignees), "labels": s.issueLabelsGraphQL(repo, i.Labels),
		"milestone": s.issueMilestoneGraphQL(repo, i.Milestone), "reactionGroups": issueReactionGroups(i.Reactions),
		"comments":                       s.issueCommentsGraphQL(repo, i.Number, "", strings.Contains(query, "comments(last: 1)")),
		"closedByPullRequestsReferences": map[string]any{"nodes": closedBy, "pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""}},
		"issueType":                      issueType, "parent": parent, "subIssues": s.issueLinksGraphQL(repo, i.SubIssues),
		"subIssuesSummary": map[string]any{"total": len(i.SubIssues), "completed": completed, "percentCompleted": percent},
		"blockedBy":        s.issueLinksGraphQL(repo, i.BlockedBy), "blocking": s.issueLinksGraphQL(repo, i.Blocking),
		"searchRepository": map[string]any{"nameWithOwner": repo.FullName()},
	}
}

// pullAsIssueGraphQL renders a pull request through IssueByNumber's
// ...on PullRequest selection, which has no issue-only fields.
func (s *Server) pullAsIssueGraphQL(repo *Repo, p *Pull, query string) map[string]any {
	state := p.State
	return map[string]any{
		"__typename": "PullRequest", "id": p.NodeID(repo), "number": p.Number, "title": p.Title, "body": p.Body,
		"state": state, "closed": state != "OPEN", "url": s.WebURL(fmt.Sprintf("%s/pull/%d", repo.FullName(), p.Number)),
		"createdAt": Time(p.CreatedAt), "updatedAt": Time(p.UpdatedAt), "closedAt": OptionalTime(p.ClosedAt),
		"author": s.issueActorGraphQL(p.Author), "assignees": s.issueUsersGraphQL(p.Assignees), "labels": s.issueLabelsGraphQL(repo, p.Labels),
		"milestone": s.issueMilestoneGraphQL(repo, p.Milestone), "reactionGroups": issueReactionGroups(nil),
		"comments": s.issueCommentsGraphQL(repo, p.Number, "", strings.Contains(query, "comments(last: 1)")),
	}
}

func issueVarString(v map[string]any, key string) string {
	s, _ := v[key].(string)
	return s
}

func issueVarInt(v map[string]any, key string) int {
	switch n := v[key].(type) {
	case float64:
		return int(n)
	case int:
		return n
	}
	return 0
}

func issueVarStrings(v map[string]any, key string) []string {
	var out []string
	switch items := v[key].(type) {
	case []any:
		for _, item := range items {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
	case string:
		out = []string{items}
	}
	return out
}

func issueNotFound(message string, path ...any) error {
	return GraphQLErrors{{Type: "NOT_FOUND", Message: message, Path: path}}
}

// issueByNodeID finds an issue by its node ID.
func (s *Server) issueByNodeID(id string) (*Repo, *Issue) {
	var repoID int64
	var number int
	if _, err := fmt.Sscanf(id, "I_%d_%d", &repoID, &number); err != nil {
		return nil, nil
	}
	for _, repo := range s.Repos {
		if repo.ID == repoID {
			return repo, repo.Issues[number]
		}
	}
	return nil, nil
}

// connection paginates nodes with numeric cursors.
func issueConnection(nodes []map[string]any, first int, after string) ([]map[string]any, map[string]any) {
	start, _ := strconv.Atoi(after)
	start = min(max(start, 0), len(nodes))
	if first <= 0 {
		first = 100
	}
	end := min(start+first, len(nodes))
	return nodes[start:end], map[string]any{"hasNextPage": end < len(nodes), "endCursor": strconv.Itoa(end)}
}

func (s *Server) issueSorted(repo *Repo) []*Issue {
	issues := make([]*Issue, 0, len(repo.Issues))
	for _, i := range repo.Issues {
		issues = append(issues, i)
	}
	sort.Slice(issues, func(a, b int) bool {
		if !issues[a].CreatedAt.Equal(issues[b].CreatedAt) {
			return issues[a].CreatedAt.After(issues[b].CreatedAt)
		}
		return issues[a].Number > issues[b].Number
	})
	return issues
}

// searchMatch evaluates a search query against an issue: qualifiers are
// ANDed, keywords must appear in the title or body, and parentheses are
// ignored. A query without repo: searches every repository, as GitHub's
// does, so tests can tell whether a client scoped its search.
func (s *Server) issueSearchMatch(repo *Repo, i *Issue, query string) bool {
	for _, token := range issueSearchTokens(query) {
		key, value, ok := strings.Cut(token, ":")
		if !ok || strings.HasPrefix(token, "\"") {
			text := strings.ToLower(strings.Trim(token, "\""))
			if text == "or" || text == "and" {
				continue
			}
			if !strings.Contains(strings.ToLower(i.Title+"\n"+i.Body), text) {
				return false
			}
			continue
		}
		value = strings.Trim(value, "\"")
		switch strings.ToLower(key) {
		case "repo":
			if !strings.EqualFold(value, repo.FullName()) {
				return false
			}
		case "type", "is":
			switch strings.ToLower(value) {
			case "issue":
			case "pr", "pull-request", "pullrequest":
				return false
			case "open":
				if i.State != "OPEN" {
					return false
				}
			case "closed":
				if i.State != "CLOSED" {
					return false
				}
			default:
				if strings.ToLower(key) == "is" || !strings.EqualFold(value, i.Type) {
					return false
				}
			}
		case "state":
			if !strings.EqualFold(value, i.State) {
				return false
			}
		case "label":
			if !slices.ContainsFunc(i.Labels, func(l string) bool { return strings.EqualFold(l, value) }) {
				return false
			}
		case "assignee":
			if !slices.ContainsFunc(i.Assignees, func(l string) bool { return strings.EqualFold(l, value) }) {
				return false
			}
		case "author":
			if !strings.EqualFold(i.Author, value) {
				return false
			}
		case "mentions":
			if !strings.Contains(strings.ToLower(i.Body), "@"+strings.ToLower(value)) {
				return false
			}
		case "milestone":
			if !strings.EqualFold(i.Milestone, value) {
				return false
			}
		case "no":
			if (value == "assignee" && len(i.Assignees) > 0) || (value == "label" && len(i.Labels) > 0) {
				return false
			}
		}
	}
	return true
}

func issueSearchTokens(query string) []string {
	var tokens []string
	var b strings.Builder
	quoted := false
	flush := func() {
		if b.Len() > 0 {
			tokens = append(tokens, b.String())
			b.Reset()
		}
	}
	for _, r := range query {
		switch {
		case r == '"':
			quoted = !quoted
			b.WriteRune(r)
		case !quoted && (r == ' ' || r == '(' || r == ')'):
			flush()
		default:
			b.WriteRune(r)
		}
	}
	flush()
	return tokens
}

func init() {
	HandleGraphQL("IssueList", func(s *Server, query string, v map[string]any) (any, error) {
		repo, err := s.RepoFromVariables(v)
		if err != nil {
			return nil, err
		}
		settings := s.IssueSettings(repo)
		if settings.Disabled {
			return map[string]any{"repository": map[string]any{"hasIssuesEnabled": false, "issues": nil}}, nil
		}
		states := issueVarStrings(v, "states")
		if len(states) == 0 {
			states = []string{"OPEN"}
		}
		var since time.Time
		if value := issueVarString(v, "since"); value != "" {
			since, _ = time.Parse(time.RFC3339, value)
		}
		var nodes []map[string]any
		for _, i := range s.issueSorted(repo) {
			switch {
			case !slices.Contains(states, i.State),
				issueVarString(v, "assignee") != "" && !slices.ContainsFunc(i.Assignees, func(a string) bool { return strings.EqualFold(a, issueVarString(v, "assignee")) }),
				issueVarString(v, "author") != "" && !strings.EqualFold(i.Author, issueVarString(v, "author")),
				issueVarString(v, "mention") != "" && !strings.Contains(strings.ToLower(i.Body), "@"+strings.ToLower(issueVarString(v, "mention"))),
				!since.IsZero() && i.UpdatedAt.Before(since):
				continue
			}
			nodes = append(nodes, s.IssueGraphQL(repo, i, query))
		}
		page, info := issueConnection(nodes, issueVarInt(v, "limit"), issueVarString(v, "endCursor"))
		return map[string]any{"repository": map[string]any{"hasIssuesEnabled": true, "issues": map[string]any{
			"totalCount": len(nodes), "nodes": page, "pageInfo": info,
		}}}, nil
	})
	HandleGraphQL("IssueSearch", func(s *Server, query string, v map[string]any) (any, error) {
		repo, err := s.RepoFromVariables(v)
		if err != nil {
			return nil, err
		}
		if s.IssueSettings(repo).Disabled {
			return map[string]any{"repository": map[string]any{"hasIssuesEnabled": false}, "search": map[string]any{"issueCount": 0, "nodes": []any{}}}, nil
		}
		search := issueVarString(v, "query")
		names := make([]string, 0, len(s.Repos))
		for name := range s.Repos {
			names = append(names, name)
		}
		sort.Strings(names)
		var nodes []map[string]any
		for _, name := range names {
			r := s.Repos[name]
			for _, i := range s.issueSorted(r) {
				if s.issueSearchMatch(r, i, search) {
					nodes = append(nodes, s.IssueGraphQL(r, i, query))
				}
			}
		}
		page, info := issueConnection(nodes, issueVarInt(v, "limit"), issueVarString(v, "after"))
		return map[string]any{
			"repository": map[string]any{"hasIssuesEnabled": true},
			"search":     map[string]any{"issueCount": len(nodes), "nodes": page, "pageInfo": info},
		}, nil
	})
	HandleGraphQL("IssueByNumber", func(s *Server, query string, v map[string]any) (any, error) {
		repo, err := s.RepoFromVariables(v)
		if err != nil {
			return nil, err
		}
		number := issueVarInt(v, "number")
		enabled := !s.IssueSettings(repo).Disabled
		var issue any
		switch {
		case repo.Issues[number] != nil && enabled:
			issue = s.IssueGraphQL(repo, repo.Issues[number], query)
		case repo.Pulls[number] != nil:
			issue = s.pullAsIssueGraphQL(repo, repo.Pulls[number], query)
		default:
			data := map[string]any{"repository": map[string]any{"hasIssuesEnabled": enabled, "issue": nil}}
			return data, issueNotFound(fmt.Sprintf("Could not resolve to an issue or pull request with the number of %d.", number), "repository", "issue")
		}
		return map[string]any{"repository": map[string]any{"hasIssuesEnabled": enabled, "issue": issue}}, nil
	})
	HandleGraphQL("CommentsForIssue", func(s *Server, _ string, v map[string]any) (any, error) {
		id := issueVarString(v, "id")
		if repo, i := s.issueByNodeID(id); i != nil {
			return map[string]any{"node": map[string]any{"comments": s.issueCommentsGraphQL(repo, i.Number, issueVarString(v, "endCursor"), false)}}, nil
		}
		for _, repo := range s.Repos {
			for _, p := range repo.Pulls {
				if p.NodeID(repo) == id {
					return map[string]any{"node": map[string]any{"comments": s.issueCommentsGraphQL(repo, p.Number, issueVarString(v, "endCursor"), false)}}, nil
				}
			}
		}
		return map[string]any{"node": nil}, issueNotFound(fmt.Sprintf("Could not resolve to a node with the global id of '%s'", id), "node")
	})
	HandleGraphQL("closedByPullRequestsReferences", func(s *Server, _ string, v map[string]any) (any, error) {
		return map[string]any{"node": map[string]any{"closedByPullRequestsReferences": map[string]any{
			"nodes": []any{}, "pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""},
		}}}, nil
	})
	HandleGraphQL("IssueProjectItems", func(s *Server, _ string, v map[string]any) (any, error) {
		repo, err := s.RepoFromVariables(v)
		if err != nil {
			return nil, err
		}
		if s.IssueSettings(repo).ProjectsScopeMissing {
			return nil, GraphQLErrors{{Type: "INSUFFICIENT_SCOPES", Message: "Your token has not been granted the required scopes to execute this query. The 'projectItems' field requires one of the following scopes: ['read:project'], but your token has only been granted the: ['repo'] scopes."}}
		}
		i := repo.Issues[issueVarInt(v, "number")]
		if i == nil {
			return nil, issueNotFound("Could not resolve to an Issue with the number of "+strconv.Itoa(issueVarInt(v, "number"))+".", "repository", "issue")
		}
		var nodes []map[string]any
		for n, p := range i.Projects {
			var status any
			if p.Status != "" {
				status = map[string]any{"optionId": "opt_" + strings.ToLower(p.Status), "name": p.Status}
			}
			nodes = append(nodes, map[string]any{"id": fmt.Sprintf("PVTI_%d", n), "project": map[string]any{"id": fmt.Sprintf("PVT_%d", n), "title": p.Title}, "status": status})
		}
		page, info := issueConnection(nodes, 100, issueVarString(v, "endCursor"))
		return map[string]any{"repository": map[string]any{"issue": map[string]any{"projectItems": map[string]any{
			"totalCount": len(nodes), "nodes": page, "pageInfo": info,
		}}}}, nil
	})
	HandleGraphQL("RepositoryMilestoneByNumber", func(s *Server, _ string, v map[string]any) (any, error) {
		repo, err := s.RepoFromVariables(v)
		if err != nil {
			return nil, err
		}
		for _, m := range s.IssueSettings(repo).Milestones {
			if m.Number == issueVarInt(v, "number") {
				return map[string]any{"repository": map[string]any{"milestone": map[string]any{"id": fmt.Sprintf("MI_%d", m.Number), "title": m.Title, "number": m.Number}}}, nil
			}
		}
		return map[string]any{"repository": map[string]any{"milestone": nil}}, nil
	})
	HandleGraphQL("IssueClose", func(s *Server, _ string, v map[string]any) (any, error) {
		input, _ := v["input"].(map[string]any)
		repo, i := s.issueByNodeID(issueVarString(input, "issueId"))
		if i == nil {
			return nil, issueNotFound("Could not resolve to a node with the global id of '"+issueVarString(input, "issueId")+"'", "closeIssue")
		}
		if dup := issueVarString(input, "duplicateIssueId"); dup != "" {
			if _, target := s.issueByNodeID(dup); target == nil {
				return nil, issueNotFound("Could not resolve to a node with the global id of '"+dup+"'", "closeIssue")
			}
			i.DuplicateOf = dup
		}
		now := s.Tick()
		i.State, i.UpdatedAt, i.ClosedAt = "CLOSED", now, &now
		i.StateReason = issueVarString(input, "stateReason")
		if i.StateReason == "" {
			i.StateReason = "COMPLETED"
		}
		return map[string]any{"closeIssue": map[string]any{"issue": map[string]any{"id": i.NodeID(repo)}}}, nil
	})
	HandleGraphQL("IssueReopen", func(s *Server, _ string, v map[string]any) (any, error) {
		input, _ := v["input"].(map[string]any)
		repo, i := s.issueByNodeID(issueVarString(input, "issueId"))
		if i == nil {
			return nil, issueNotFound("Could not resolve to a node with the global id of '"+issueVarString(input, "issueId")+"'", "reopenIssue")
		}
		i.State, i.StateReason, i.UpdatedAt, i.ClosedAt = "OPEN", "REOPENED", s.Tick(), nil
		return map[string]any{"reopenIssue": map[string]any{"issue": map[string]any{"id": i.NodeID(repo)}}}, nil
	})

	HandleREST("POST /repos/{owner}/{repo}/issues", func(s *Server, w http.ResponseWriter, r *http.Request) {
		repo := s.RepoFromPath(w, r)
		if repo == nil {
			return
		}
		if s.IssueSettings(repo).Disabled {
			WriteJSON(w, http.StatusGone, map[string]string{"message": "Issues are disabled for this repo"})
			return
		}
		var in struct {
			Title     string   `json:"title"`
			Body      string   `json:"body"`
			Labels    []string `json:"labels"`
			Assignees []string `json:"assignees"`
			Milestone *int     `json:"milestone"`
		}
		if err := DecodeBody(r, &in); err != nil || strings.TrimSpace(in.Title) == "" {
			ValidationFailed(w, "title wasn't supplied")
			return
		}
		i := s.AddIssue(repo, in.Title, in.Body)
		for _, name := range in.Labels {
			if s.issueLabel(repo, name) == nil {
				s.AddLabel(repo, name, "", "ededed")
			}
			i.Labels = append(i.Labels, s.issueLabel(repo, name).Name)
		}
		i.Assignees = in.Assignees
		if in.Milestone != nil {
			for _, m := range s.IssueSettings(repo).Milestones {
				if m.Number == *in.Milestone {
					i.Milestone = m.Title
				}
			}
		}
		WriteJSON(w, http.StatusCreated, s.IssueREST(repo, i))
	})
	HandleREST("PATCH /repos/{owner}/{repo}/issues/{number}", func(s *Server, w http.ResponseWriter, r *http.Request) {
		repo := s.RepoFromPath(w, r)
		if repo == nil {
			return
		}
		number, _ := strconv.Atoi(r.PathValue("number"))
		var in struct {
			State string `json:"state"`
		}
		if err := DecodeBody(r, &in); err != nil || (in.State != "open" && in.State != "closed") {
			ValidationFailed(w, "state is not included in the list")
			return
		}
		now := s.Tick()
		switch {
		case repo.Pulls[number] != nil:
			p := repo.Pulls[number]
			if p.State == "MERGED" {
				ValidationFailed(w, "Cannot change the state of a merged pull request")
				return
			}
			p.State, p.UpdatedAt = strings.ToUpper(in.State), now
			p.ClosedAt = nil
			if in.State == "closed" {
				p.ClosedAt = &now
			}
			WriteJSON(w, http.StatusOK, map[string]any{"number": number, "state": in.State})
		case repo.Issues[number] != nil:
			i := repo.Issues[number]
			i.State, i.UpdatedAt, i.ClosedAt = strings.ToUpper(in.State), now, nil
			if in.State == "closed" {
				i.ClosedAt = &now
			}
			WriteJSON(w, http.StatusOK, s.IssueREST(repo, i))
		default:
			NotFound(w)
		}
	})
	HandleREST("GET /repos/{owner}/{repo}/labels", func(s *Server, w http.ResponseWriter, r *http.Request) {
		repo := s.RepoFromPath(w, r)
		if repo == nil {
			return
		}
		items := []map[string]any{}
		for _, l := range s.IssueSettings(repo).Labels {
			items = append(items, map[string]any{"node_id": issueLabelNodeID(repo, l.Name), "name": l.Name, "description": l.Description, "color": l.Color})
		}
		Paginate(w, r, items)
	})
	HandleREST("GET /repos/{owner}/{repo}/milestones", func(s *Server, w http.ResponseWriter, r *http.Request) {
		repo := s.RepoFromPath(w, r)
		if repo == nil {
			return
		}
		state := r.URL.Query().Get("state")
		items := []map[string]any{}
		for _, m := range s.IssueSettings(repo).Milestones {
			if state != "all" && !strings.EqualFold(m.State, issueCmpOr(state, "open")) {
				continue
			}
			items = append(items, map[string]any{"number": m.Number, "title": m.Title, "description": m.Description, "state": strings.ToLower(m.State), "due_on": OptionalTime(m.DueOn)})
		}
		Paginate(w, r, items)
	})
	HandleREST("GET /repos/{owner}/{repo}/assignees/{login}", func(s *Server, w http.ResponseWriter, r *http.Request) {
		repo := s.RepoFromPath(w, r)
		if repo == nil {
			return
		}
		login := r.PathValue("login")
		if s.User(login) == nil || slices.ContainsFunc(s.IssueSettings(repo).Unassignable, func(u string) bool { return strings.EqualFold(u, login) }) {
			NotFound(w)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func issueCmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// IssueREST renders the REST issue object.
func (s *Server) IssueREST(repo *Repo, i *Issue) map[string]any {
	user := s.User(i.Author)
	var userREST map[string]any
	if user != nil {
		userREST = user.REST()
	} else {
		userREST = map[string]any{"login": i.Author, "type": "User"}
	}
	labels := []map[string]any{}
	for _, name := range i.Labels {
		l := s.issueLabel(repo, name)
		if l == nil {
			l = &IssueLabel{Name: name, Color: "ededed"}
		}
		labels = append(labels, map[string]any{"node_id": issueLabelNodeID(repo, l.Name), "name": l.Name, "description": l.Description, "color": l.Color})
	}
	assignees := []map[string]any{}
	for _, login := range i.Assignees {
		if u := s.User(login); u != nil {
			assignees = append(assignees, u.REST())
		}
	}
	var milestone any
	for _, m := range s.IssueSettings(repo).Milestones {
		if m.Title == i.Milestone && i.Milestone != "" {
			milestone = map[string]any{"number": m.Number, "title": m.Title, "description": m.Description, "due_on": OptionalTime(m.DueOn)}
		}
	}
	return map[string]any{
		"id": int64(i.Number) + repo.ID*1000, "node_id": i.NodeID(repo), "number": i.Number, "title": i.Title, "body": i.Body,
		"state": strings.ToLower(i.State), "state_reason": strings.ToLower(i.StateReason), "html_url": s.IssueURL(repo, i),
		"user": userREST, "labels": labels, "assignees": assignees, "milestone": milestone,
		"comments": len(repo.Comments[i.Number]), "created_at": Time(i.CreatedAt), "updated_at": Time(i.UpdatedAt),
		"closed_at": OptionalTime(i.ClosedAt),
	}
}
