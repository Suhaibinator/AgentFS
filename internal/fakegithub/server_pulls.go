package fakegithub

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Owner: group G1 (pr-read). Read handlers for pull requests, reviews,
// checks and statuses. GraphQL operations render GitHub's wire format from
// the model and return only the top-level fields that the query's
// "fragment ... on PullRequest" selections request, so a provider that
// forgets to select a field sees it missing, as it would on GitHub; a field
// the fake does not know fails the request.
//
// Operations: PullRequestList, PullRequestSearch, PullRequestByNumber,
// PullRequestForBranch, CommentsForPullRequest, ReviewsForPullRequest,
// PullRequestStatusChecks and PullRequestStatus. REST: GET
// /repos/{owner}/{repo}/pulls/{number} (JSON, or the diff and patch media
// types) and GET /repos/{owner}/{repo}/pulls/{number}/files.

// Pull is a pull request.
type Pull struct {
	Number      int
	Title, Body string
	Author      string
	// State is OPEN, CLOSED or MERGED.
	State      string
	Draft      bool
	Base, Head string
	// HeadOwner and HeadRepo name the head repository; empty means the
	// base repository (not a fork).
	HeadOwner, HeadRepo string
	HeadSHA, BaseSHA    string
	Labels              []string
	Assignees           []string
	// ReviewRequests are logins, or "ORG/SLUG" for teams.
	ReviewRequests []string
	Milestone      string
	Additions      int
	Deletions      int
	Files          []PullFile
	// Commits are the pull request's commits, oldest first.
	Commits []PullCommit
	// Diff is the unified diff served for the diff media type.
	Diff string
	// Patch is the format-patch series served for the patch media type.
	Patch               string
	Mergeable           string // MERGEABLE, CONFLICTING or UNKNOWN
	MergeStateStatus    string
	ReviewDecision      string
	MaintainerCanModify bool
	// AutoMerge, when set, is the enabled auto-merge method (MERGE, SQUASH
	// or REBASE), enabled by AutoMergeBy.
	AutoMerge, AutoMergeBy string
	// RequiresStrictStatusChecks is the base branch protection setting.
	RequiresStrictStatusChecks bool
	CreatedAt                  time.Time
	UpdatedAt                  time.Time
	ClosedAt                   *time.Time
	ClosedBy                   string // login of the last closer
	MergedAt                   *time.Time
	MergedBy                   string
	MergeCommitSHA             string
}

// PullFile is a changed file.
type PullFile struct {
	Path                 string
	Additions, Deletions int
	Status               string // added, modified, removed, renamed
}

// PullCommit is a commit on a pull request.
type PullCommit struct {
	SHA                                  string
	Headline, Body                       string
	AuthorName, AuthorEmail, AuthorLogin string
	Date                                 time.Time
}

// NodeID returns a GraphQL node ID.
func (p *Pull) NodeID(repo *Repo) string { return fmt.Sprintf("PR_%d_%d", repo.ID, p.Number) }

// IsCrossRepository reports whether the head is in another repository.
func (p *Pull) IsCrossRepository(repo *Repo) bool {
	return p.HeadOwner != "" && (p.HeadOwner != repo.Owner || (p.HeadRepo != "" && p.HeadRepo != repo.Name))
}

// Review is a pull request review.
type Review struct {
	ID          int64
	Author      string
	Body        string
	State       string // APPROVED, CHANGES_REQUESTED, COMMENTED, DISMISSED, PENDING
	CommitSHA   string
	SubmittedAt time.Time
	// Association is the author association, such as NONE or MEMBER.
	Association string
}

// NodeID returns a GraphQL node ID.
func (r *Review) NodeID() string { return fmt.Sprintf("PRR_%d", r.ID) }

// Check is a check run (Kind "CheckRun") or commit status (Kind
// "StatusContext").
type Check struct {
	ID          int64
	Kind        string
	Name        string
	Workflow    string
	Status      string // QUEUED, IN_PROGRESS, COMPLETED (check runs)
	Conclusion  string // SUCCESS, FAILURE, ... (check runs)
	State       string // SUCCESS, FAILURE, PENDING, ERROR (statuses)
	Description string
	Event       string
	URL         string
	Required    bool
	// StartedAt is a check run's start, or a status's creation time.
	StartedAt   *time.Time
	CompletedAt *time.Time
}

// AddPull adds a same-repository pull request from head into the default
// branch. Call before requests start or with the lock held.
func (s *Server) AddPull(repo *Repo, head, title, body string) *Pull {
	now := s.Tick()
	if _, ok := repo.Branches[head]; !ok {
		repo.Branches[head] = fmt.Sprintf("%040x", s.NextID())
	}
	p := &Pull{
		Number: repo.NextNumber(), Title: title, Body: body, Author: s.Viewer, State: "OPEN",
		Base: repo.DefaultBranch, Head: head, HeadSHA: repo.Branches[head], BaseSHA: repo.Branches[repo.DefaultBranch],
		Mergeable: "MERGEABLE", MergeStateStatus: "CLEAN", MaintainerCanModify: true, CreatedAt: now, UpdatedAt: now,
	}
	repo.Pulls[p.Number] = p
	return p
}

// PullURL returns a pull request's web URL.
func (s *Server) PullURL(repo *Repo, p *Pull) string {
	return s.WebURL(fmt.Sprintf("%s/pull/%d", repo.FullName(), p.Number))
}

// AddReview adds a submitted review to a pull request. Call before requests
// start or with the lock held.
func (s *Server) AddReview(repo *Repo, number int, author, state, body string) *Review {
	s.addActor(author, "", "User")
	r := &Review{ID: s.NextID(), Author: author, Body: body, State: state, SubmittedAt: s.Tick(), Association: "NONE"}
	if p := repo.Pulls[number]; p != nil {
		r.CommitSHA = p.HeadSHA
	}
	repo.Reviews[number] = append(repo.Reviews[number], r)
	return r
}

// AddCheck adds a check run (the default Kind) or status to a commit. Call
// before requests start or with the lock held.
func (s *Server) AddCheck(repo *Repo, sha string, c Check) *Check {
	c.ID = s.NextID()
	if c.Kind == "" {
		c.Kind = "CheckRun"
	}
	repo.Checks[sha] = append(repo.Checks[sha], &c)
	return &c
}

var (
	pullFixturesMu sync.Mutex
	pullFixtures   = map[*Server]map[string]json.RawMessage{}
)

// SetGraphQLFixture makes this server answer a pull request read operation
// with a recorded response body ({"data": ...}), such as a GitHub CLI test
// fixture, instead of rendering the model.
func (s *Server) SetGraphQLFixture(operation string, body []byte) {
	var response struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		s.Fatalf("invalid fixture for %s: %v", operation, err)
	}
	pullFixturesMu.Lock()
	defer pullFixturesMu.Unlock()
	if pullFixtures[s] == nil {
		pullFixtures[s] = map[string]json.RawMessage{}
		if cleaner, ok := s.t.(interface{ Cleanup(func()) }); ok {
			cleaner.Cleanup(func() {
				pullFixturesMu.Lock()
				defer pullFixturesMu.Unlock()
				delete(pullFixtures, s)
			})
		}
	}
	pullFixtures[s][operation] = response.Data
}

func handlePullGraphQL(operation string, handler GraphQLHandler) {
	HandleGraphQL(operation, func(s *Server, query string, variables map[string]any) (any, error) {
		pullFixturesMu.Lock()
		fixture, ok := pullFixtures[s][operation]
		pullFixturesMu.Unlock()
		if ok {
			return fixture, nil
		}
		return handler(s, query, variables)
	})
}

// nestedPage is the page size of nested connections (comments, reviews,
// checks); queries always request first:100.
const nestedPage = 100

var (
	fragmentPattern  = regexp.MustCompile(`fragment\s+[A-Za-z_][A-Za-z0-9_]*\s+on\s+PullRequest\s*\{`)
	selectionPattern = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)\s*:\s*[A-Za-z_][A-Za-z0-9_]*|\.\.\.\s*[A-Za-z_][A-Za-z0-9_]*|[A-Za-z_][A-Za-z0-9_]*`)
)

// PullRequestSelection returns the top-level field names (aliases where
// given) of every "fragment NAME on PullRequest" in query. Fragment spreads
// are skipped; their fragments contribute their own fields.
func PullRequestSelection(query string) []string {
	var names []string
	for _, loc := range fragmentPattern.FindAllStringIndex(query, -1) {
		depth := 1
		var top strings.Builder
		for _, c := range []byte(query[loc[1]:]) {
			switch c {
			case '{', '(':
				depth++
				continue
			case '}', ')':
				depth--
				continue
			}
			if depth == 0 {
				break
			}
			if depth == 1 {
				top.WriteByte(c)
			}
		}
		for _, m := range selectionPattern.FindAllStringSubmatch(top.String(), -1) {
			switch {
			case strings.HasPrefix(m[0], "..."):
			case m[1] != "":
				names = append(names, m[1])
			default:
				names = append(names, m[0])
			}
		}
	}
	return names
}

// selectPull reduces a rendered pull request to the selected fields.
func selectPull(node map[string]any, selection []string) (map[string]any, error) {
	out := make(map[string]any, len(selection))
	for _, name := range selection {
		value, ok := node[name]
		if !ok {
			return nil, GraphQLErrors{{Message: fmt.Sprintf("Field '%s' doesn't exist on type 'PullRequest'", name), Type: "undefinedField"}}
		}
		out[name] = value
	}
	return out, nil
}

// actorNode renders an actor; withUser adds the User-only id and name, as
// "...on User{id,name}" selects them.
func (s *Server) actorNode(login string, withUser bool) map[string]any {
	if login == "" {
		return nil
	}
	u := s.User(login)
	if u == nil {
		u = s.addActor(login, "", "User")
	}
	node := map[string]any{"login": u.Login, "__typename": u.Type}
	if withUser && u.Type == "User" {
		node["id"], node["name"] = u.NodeID(), u.Name
	}
	return node
}

func page[T any](items []T, after string) ([]T, map[string]any) {
	start := 0
	if after != "" {
		if n, err := strconv.Atoi(after); err == nil && n >= 0 {
			start = min(n, len(items))
		}
	}
	end := min(start+nestedPage, len(items))
	info := map[string]any{"hasNextPage": end < len(items), "endCursor": nil}
	if end > start {
		info["endCursor"] = strconv.Itoa(end)
	}
	return items[start:end], info
}

func (s *Server) commentsConnection(repo *Repo, number int, after string) map[string]any {
	all := repo.Comments[number]
	items, info := page(all, after)
	nodes := make([]any, 0, len(items))
	for _, c := range items {
		nodes = append(nodes, map[string]any{
			"id": c.NodeID(), "author": s.actorNode(c.Author, true), "authorAssociation": c.Association,
			"body": c.Body, "createdAt": Time(c.CreatedAt), "includesCreatedEdit": !c.UpdatedAt.Equal(c.CreatedAt),
			"isMinimized": false, "minimizedReason": "", "reactionGroups": []any{},
			"url": s.CommentURL(repo, number, c), "viewerDidAuthor": strings.EqualFold(c.Author, s.Viewer),
		})
	}
	return map[string]any{"nodes": nodes, "pageInfo": info, "totalCount": len(all)}
}

func (s *Server) reviewNode(repo *Repo, number int, r *Review) map[string]any {
	return map[string]any{
		"id": r.NodeID(), "author": map[string]any{"login": r.Author}, "authorAssociation": r.Association,
		"submittedAt": Time(r.SubmittedAt), "body": r.Body, "state": r.State, "commit": map[string]any{"oid": r.CommitSHA},
		"reactionGroups": []any{}, "includesCreatedEdit": false,
		"url": s.WebURL(fmt.Sprintf("%s/pull/%d#pullrequestreview-%d", repo.FullName(), number, r.ID)),
	}
}

func (s *Server) reviewsConnection(repo *Repo, number int, after string) map[string]any {
	all := repo.Reviews[number]
	items, info := page(all, after)
	nodes := make([]any, 0, len(items))
	for _, r := range items {
		nodes = append(nodes, s.reviewNode(repo, number, r))
	}
	return map[string]any{"nodes": nodes, "pageInfo": info, "totalCount": len(all)}
}

// latestReviews returns each author's most recent submitted review.
func (s *Server) latestReviews(repo *Repo, number int) map[string]any {
	latest := map[string]*Review{}
	var order []string
	for _, r := range repo.Reviews[number] {
		if r.State == "PENDING" {
			continue
		}
		key := strings.ToLower(r.Author)
		if _, ok := latest[key]; !ok {
			order = append(order, key)
		}
		latest[key] = r
	}
	nodes := make([]any, 0, len(order))
	for _, key := range order {
		nodes = append(nodes, s.reviewNode(repo, number, latest[key]))
	}
	return map[string]any{"nodes": nodes}
}

func checkNode(c *Check) map[string]any {
	if c.Kind == "StatusContext" {
		return map[string]any{
			"__typename": c.Kind, "context": c.Name, "state": c.State, "targetUrl": c.URL,
			"createdAt": OptionalTime(c.StartedAt), "description": c.Description, "isRequired": c.Required,
		}
	}
	return map[string]any{
		"__typename": "CheckRun", "name": c.Name, "status": c.Status, "conclusion": nilIfEmpty(c.Conclusion),
		"startedAt": OptionalTime(c.StartedAt), "completedAt": OptionalTime(c.CompletedAt), "detailsUrl": c.URL,
		"checkSuite": map[string]any{"workflowRun": map[string]any{"event": c.Event, "workflow": map[string]any{"name": c.Workflow}}},
		"isRequired": c.Required,
	}
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// rollup renders statusCheckRollup: commits(last:1) for a pull request:
// no nodes without a head commit, a null rollup without checks.
func (s *Server) rollup(repo *Repo, p *Pull, after string) map[string]any {
	if p.HeadSHA == "" {
		return map[string]any{"nodes": []any{}}
	}
	checks := repo.Checks[p.HeadSHA]
	var rollup any
	if len(checks) > 0 {
		items, info := page(checks, after)
		nodes := make([]any, 0, len(items))
		for _, c := range items {
			nodes = append(nodes, checkNode(c))
		}
		rollup = map[string]any{"contexts": map[string]any{"nodes": nodes, "pageInfo": info}}
	}
	return map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{"statusCheckRollup": rollup}}}}
}

// PullNode renders every field of a pull request in GraphQL form, keyed by
// the names queries select (including the statusCheckRollup and
// searchRepository aliases). Call with the lock held.
func (s *Server) PullNode(repo *Repo, p *Pull) map[string]any {
	headOwner, headName := repo.Owner, repo.Name
	if p.HeadOwner != "" {
		headOwner = p.HeadOwner
		if p.HeadRepo != "" {
			headName = p.HeadRepo
		}
	}
	var headRepository any
	if head := s.Repo(headOwner + "/" + headName); head != nil {
		headRepository = map[string]any{"id": head.NodeID(), "name": head.Name, "nameWithOwner": head.FullName()}
	}
	labels := make([]any, 0, len(p.Labels))
	for _, name := range p.Labels {
		labels = append(labels, map[string]any{"id": "LA_" + name, "name": name, "description": "", "color": "ededed"})
	}
	assignees := make([]any, 0, len(p.Assignees))
	for _, login := range p.Assignees {
		u := s.User(login)
		if u == nil {
			u = s.addActor(login, "", "User")
		}
		assignees = append(assignees, map[string]any{"id": u.NodeID(), "login": u.Login, "name": u.Name, "databaseId": u.ID})
	}
	requests := make([]any, 0, len(p.ReviewRequests))
	for _, login := range p.ReviewRequests {
		if org, slug, ok := strings.Cut(login, "/"); ok {
			requests = append(requests, map[string]any{"requestedReviewer": map[string]any{
				"__typename": "Team", "organization": map[string]any{"login": org}, "name": slug, "slug": slug}})
			continue
		}
		node := s.actorNode(login, false)
		if u := s.User(login); u != nil && u.Type == "User" {
			node["name"] = u.Name
		}
		requests = append(requests, map[string]any{"requestedReviewer": node})
	}
	files := make([]any, 0, len(p.Files))
	for _, f := range p.Files {
		change := strings.ToUpper(f.Status)
		if change == "REMOVED" {
			change = "DELETED"
		}
		files = append(files, map[string]any{"path": f.Path, "additions": f.Additions, "deletions": f.Deletions, "changeType": change})
	}
	commits := make([]any, 0, len(p.Commits))
	for _, c := range p.Commits {
		var user any
		if c.AuthorLogin != "" {
			user = s.actorNode(c.AuthorLogin, true)
		}
		commits = append(commits, map[string]any{"commit": map[string]any{
			"oid": c.SHA, "messageHeadline": c.Headline, "messageBody": c.Body,
			"committedDate": Time(c.Date), "authoredDate": Time(c.Date),
			"authors": map[string]any{"nodes": []any{map[string]any{"name": c.AuthorName, "email": c.AuthorEmail, "user": user}}},
		}})
	}
	var milestone any
	if p.Milestone != "" {
		milestone = map[string]any{"number": 1, "title": p.Milestone, "description": "", "dueOn": nil}
	}
	var autoMerge any
	if p.AutoMerge != "" {
		autoMerge = map[string]any{"authorEmail": nil, "commitBody": nil, "commitHeadline": nil,
			"mergeMethod": p.AutoMerge, "enabledAt": Time(p.UpdatedAt), "enabledBy": s.actorNode(p.AutoMergeBy, true)}
	}
	var mergeCommit any
	if p.MergeCommitSHA != "" {
		mergeCommit = map[string]any{"oid": p.MergeCommitSHA}
	}
	var mergedBy any
	if p.MergedBy != "" {
		mergedBy = s.actorNode(p.MergedBy, true)
	}
	owner := s.actorNode(headOwner, false)
	if u := s.User(headOwner); u != nil {
		owner["id"] = u.NodeID()
		if u.Type == "User" {
			owner["name"] = u.Name
		}
	}
	return map[string]any{
		"id": p.NodeID(repo), "fullDatabaseId": strconv.FormatInt(repo.ID*100000+int64(p.Number), 10),
		"number": p.Number, "title": p.Title, "body": p.Body, "state": p.State, "closed": p.State != "OPEN",
		"url": s.PullURL(repo, p), "isDraft": p.Draft, "baseRefName": p.Base, "baseRefOid": p.BaseSHA,
		"headRefName": p.Head, "headRefOid": p.HeadSHA, "isCrossRepository": p.IsCrossRepository(repo),
		"maintainerCanModify": p.MaintainerCanModify, "mergeable": p.Mergeable, "mergeStateStatus": p.MergeStateStatus,
		"reviewDecision": nilIfEmpty(p.ReviewDecision), "additions": p.Additions, "deletions": p.Deletions,
		"changedFiles": len(p.Files), "createdAt": Time(p.CreatedAt), "updatedAt": Time(p.UpdatedAt),
		"closedAt": OptionalTime(p.ClosedAt), "mergedAt": OptionalTime(p.MergedAt),
		"author": s.actorNode(p.Author, true), "mergedBy": mergedBy, "headRepositoryOwner": owner,
		"headRepository":          headRepository,
		"assignees":               map[string]any{"nodes": assignees, "totalCount": len(assignees)},
		"labels":                  map[string]any{"nodes": labels, "totalCount": len(labels)},
		"projectItems":            map[string]any{"nodes": []any{}, "totalCount": 0},
		"milestone":               milestone,
		"reactionGroups":          []any{},
		"mergeCommit":             mergeCommit,
		"potentialMergeCommit":    nil,
		"autoMergeRequest":        autoMerge,
		"comments":                s.commentsConnection(repo, p.Number, ""),
		"reviewRequests":          map[string]any{"nodes": requests},
		"reviews":                 s.reviewsConnection(repo, p.Number, ""),
		"latestReviews":           s.latestReviews(repo, p.Number),
		"files":                   map[string]any{"nodes": files},
		"commits":                 map[string]any{"nodes": commits, "totalCount": len(commits)},
		"baseRef":                 map[string]any{"branchProtectionRule": map[string]any{"requiresStrictStatusChecks": p.RequiresStrictStatusChecks, "requiredApprovingReviewCount": 0}},
		"statusCheckRollup":       s.rollup(repo, p, ""),
		"closingIssuesReferences": map[string]any{"nodes": []any{}, "pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil}},
		"searchRepository":        map[string]any{"nameWithOwner": repo.FullName()},
	}
}

func (s *Server) selectedPull(repo *Repo, p *Pull, selection []string) (map[string]any, error) {
	return selectPull(s.PullNode(repo, p), selection)
}

func stringVar(variables map[string]any, name string) string {
	value, _ := variables[name].(string)
	return value
}

func intVar(variables map[string]any, name string, fallback int) int {
	if value, ok := variables[name].(float64); ok {
		return int(value)
	}
	return fallback
}

func stringsVar(variables map[string]any, name string) []string {
	values, _ := variables[name].([]any)
	out := make([]string, 0, len(values))
	for _, v := range values {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// pullsNewestFirst lists a repository's pull requests by creation, newest
// first, as orderBy CREATED_AT DESC does.
func pullsNewestFirst(repo *Repo) []*Pull {
	pulls := make([]*Pull, 0, len(repo.Pulls))
	for _, p := range repo.Pulls {
		pulls = append(pulls, p)
	}
	sort.Slice(pulls, func(i, j int) bool {
		if !pulls[i].CreatedAt.Equal(pulls[j].CreatedAt) {
			return pulls[i].CreatedAt.After(pulls[j].CreatedAt)
		}
		return pulls[i].Number > pulls[j].Number
	})
	return pulls
}

func (s *Server) pullFromVariables(variables map[string]any, numberVar string) (*Repo, *Pull, error) {
	repo, err := s.RepoFromVariables(variables)
	if err != nil {
		return nil, nil, err
	}
	number := intVar(variables, numberVar, 0)
	p := repo.Pulls[number]
	if p == nil {
		return repo, nil, GraphQLErrors{{Type: "NOT_FOUND", Message: fmt.Sprintf("Could not resolve to a PullRequest with the number of %d.", number), Path: []any{"repository", "pullRequest"}}}
	}
	return repo, p, nil
}

type repoPull struct {
	repo *Repo
	pull *Pull
}

func init() {
	handlePullGraphQL("PullRequestList", func(s *Server, query string, v map[string]any) (any, error) {
		repo, err := s.RepoFromVariables(v)
		if err != nil {
			return nil, err
		}
		states := stringsVar(v, "state")
		if len(states) == 0 {
			states = []string{"OPEN"}
		}
		base, head := stringVar(v, "baseBranch"), stringVar(v, "headBranch")
		var matched []repoPull
		for _, p := range pullsNewestFirst(repo) {
			if slices.Contains(states, p.State) && (base == "" || p.Base == base) && (head == "" || p.Head == head) {
				matched = append(matched, repoPull{repo, p})
			}
		}
		connection, err := s.pullConnection(matched, query, v, "totalCount")
		if err != nil {
			return nil, err
		}
		return map[string]any{"repository": map[string]any{"pullRequests": connection}}, nil
	})
	handlePullGraphQL("PullRequestSearch", func(s *Server, query string, v map[string]any) (any, error) {
		if kind := stringVar(v, "type"); kind != "ISSUE" && kind != "ISSUE_ADVANCED" {
			return nil, errors.New("unsupported search type")
		}
		connection, err := s.pullConnection(s.searchPulls(stringVar(v, "q")), query, v, "issueCount")
		if err != nil {
			return nil, err
		}
		return map[string]any{"search": connection}, nil
	})
	handlePullGraphQL("PullRequestByNumber", func(s *Server, query string, v map[string]any) (any, error) {
		repo, p, err := s.pullFromVariables(v, "pr_number")
		if err != nil {
			return map[string]any{"repository": map[string]any{"pullRequest": nil}}, err
		}
		node, err := s.selectedPull(repo, p, PullRequestSelection(query))
		if err != nil {
			return nil, err
		}
		return map[string]any{"repository": map[string]any{"pullRequest": node}}, nil
	})
	handlePullGraphQL("PullRequestForBranch", func(s *Server, query string, v map[string]any) (any, error) {
		repo, err := s.RepoFromVariables(v)
		if err != nil {
			return nil, err
		}
		head := stringVar(v, "headRefName")
		states := stringsVar(v, "states")
		selection := PullRequestSelection(query)
		nodes := []any{}
		for _, p := range pullsNewestFirst(repo) {
			if p.Head != head || (len(states) > 0 && !slices.Contains(states, p.State)) {
				continue
			}
			node, err := s.selectedPull(repo, p, selection)
			if err != nil {
				return nil, err
			}
			nodes = append(nodes, node)
			if len(nodes) == 30 {
				break
			}
		}
		return map[string]any{"repository": map[string]any{
			"pullRequests":     map[string]any{"nodes": nodes},
			"defaultBranchRef": map[string]any{"name": repo.DefaultBranch},
		}}, nil
	})
	handlePullGraphQL("CommentsForPullRequest", func(s *Server, _ string, v map[string]any) (any, error) {
		repo, p, err := s.pullFromVariables(v, "number")
		if err != nil {
			return nil, err
		}
		return map[string]any{"repository": map[string]any{"pullRequest": map[string]any{
			"comments": s.commentsConnection(repo, p.Number, stringVar(v, "endCursor"))}}}, nil
	})
	handlePullGraphQL("ReviewsForPullRequest", func(s *Server, _ string, v map[string]any) (any, error) {
		repo, p, err := s.pullFromVariables(v, "number")
		if err != nil {
			return nil, err
		}
		return map[string]any{"repository": map[string]any{"pullRequest": map[string]any{
			"reviews": s.reviewsConnection(repo, p.Number, stringVar(v, "endCursor"))}}}, nil
	})
	handlePullGraphQL("PullRequestStatusChecks", func(s *Server, _ string, v map[string]any) (any, error) {
		repo, p, err := s.pullFromVariables(v, "number")
		if err != nil {
			return map[string]any{"repository": map[string]any{"pullRequest": nil}}, err
		}
		return map[string]any{"repository": map[string]any{"pullRequest": map[string]any{
			"statusCheckRollup": s.rollup(repo, p, stringVar(v, "endCursor"))}}}, nil
	})
	handlePullGraphQL("PullRequestStatus", func(s *Server, query string, v map[string]any) (any, error) {
		repo, err := s.RepoFromVariables(v)
		if err != nil {
			return nil, err
		}
		perPage := intVar(v, "per_page", 10)
		selection := PullRequestSelection(query)
		render := func(pulls []repoPull) (map[string]any, error) {
			edges := []any{}
			for _, rp := range pulls[:min(perPage, len(pulls))] {
				node, err := s.selectedPull(rp.repo, rp.pull, selection)
				if err != nil {
					return nil, err
				}
				edges = append(edges, map[string]any{"node": node})
			}
			return map[string]any{"totalCount": len(pulls), "edges": edges}, nil
		}
		head := stringVar(v, "headRefName")
		var current []repoPull
		for _, p := range pullsNewestFirst(repo) {
			if p.Head == head {
				current = append(current, repoPull{repo, p})
			}
		}
		branch, err := render(current)
		if err != nil {
			return nil, err
		}
		created, err := render(s.searchPulls(stringVar(v, "viewerQuery")))
		if err != nil {
			return nil, err
		}
		review, err := render(s.searchPulls(stringVar(v, "reviewerQuery")))
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"repository":      map[string]any{"defaultBranchRef": map[string]any{"name": repo.DefaultBranch}, "pullRequests": branch},
			"viewerCreated":   created,
			"reviewRequested": review,
		}, nil
	})

	HandleREST("GET /repos/{owner}/{repo}/pulls/{number}", func(s *Server, w http.ResponseWriter, r *http.Request) {
		repo, p := s.pullFromPath(w, r)
		if p == nil {
			return
		}
		switch accept := r.Header.Get("Accept"); {
		case strings.Contains(accept, "application/vnd.github.v3.diff"):
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte(p.Diff))
		case strings.Contains(accept, "application/vnd.github.v3.patch"):
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte(p.Patch))
		default:
			writeJSON(w, http.StatusOK, s.PullREST(repo, p))
		}
	})
	HandleREST("GET /repos/{owner}/{repo}/pulls/{number}/files", func(s *Server, w http.ResponseWriter, r *http.Request) {
		_, p := s.pullFromPath(w, r)
		if p == nil {
			return
		}
		items := make([]map[string]any, 0, len(p.Files))
		for _, f := range p.Files {
			items = append(items, map[string]any{"filename": f.Path, "status": f.Status, "additions": f.Additions,
				"deletions": f.Deletions, "changes": f.Additions + f.Deletions})
		}
		Paginate(w, r, items)
	})
}

func (s *Server) pullFromPath(w http.ResponseWriter, r *http.Request) (*Repo, *Pull) {
	repo := s.repoFromPath(w, r)
	if repo == nil {
		return nil, nil
	}
	number, err := strconv.Atoi(r.PathValue("number"))
	p := repo.Pulls[number]
	if err != nil || p == nil {
		NotFound(w)
		return nil, nil
	}
	return repo, p
}

// PullREST renders the REST pull request object. Call with the lock held.
func (s *Server) PullREST(repo *Repo, p *Pull) map[string]any {
	state := "open"
	if p.State != "OPEN" {
		state = "closed"
	}
	headRepo := repo
	if p.HeadOwner != "" {
		name := repo.Name
		if p.HeadRepo != "" {
			name = p.HeadRepo
		}
		headRepo = s.Repo(p.HeadOwner + "/" + name)
	}
	head := map[string]any{"ref": p.Head, "sha": p.HeadSHA, "label": p.Head, "repo": nil}
	if headRepo != nil {
		head["repo"] = map[string]any{"full_name": headRepo.FullName(), "name": headRepo.Name}
		head["label"] = headRepo.Owner + ":" + p.Head
	}
	return map[string]any{
		"id": p.Number, "node_id": p.NodeID(repo), "number": p.Number, "title": p.Title, "body": p.Body,
		"state": state, "draft": p.Draft, "merged": p.State == "MERGED", "html_url": s.PullURL(repo, p),
		"user": s.actorNode(p.Author, false), "head": head,
		"base":       map[string]any{"ref": p.Base, "sha": p.BaseSHA, "label": repo.Owner + ":" + p.Base},
		"created_at": Time(p.CreatedAt), "updated_at": Time(p.UpdatedAt),
		"closed_at": OptionalTime(p.ClosedAt), "merged_at": OptionalTime(p.MergedAt),
		"mergeable_state": strings.ToLower(p.MergeStateStatus), "maintainer_can_modify": p.MaintainerCanModify,
		"merge_commit_sha": nilIfEmpty(p.MergeCommitSHA), "additions": p.Additions, "deletions": p.Deletions,
		"changed_files": len(p.Files),
	}
}

// pullConnection renders the page of pulls selected by the limit and
// endCursor variables, with the total under totalKey.
func (s *Server) pullConnection(pulls []repoPull, query string, v map[string]any, totalKey string) (map[string]any, error) {
	limit := intVar(v, "limit", 30)
	if limit < 1 || limit > 100 {
		return nil, fmt.Errorf("first must be between 1 and 100, got %d", limit)
	}
	start := 0
	if after := stringVar(v, "endCursor"); after != "" {
		n, err := strconv.Atoi(after)
		if err != nil || n < 0 {
			return nil, errors.New("invalid cursor")
		}
		start = min(n, len(pulls))
	}
	end := min(start+limit, len(pulls))
	selection := PullRequestSelection(query)
	nodes := make([]any, 0, end-start)
	for _, rp := range pulls[start:end] {
		node, err := s.selectedPull(rp.repo, rp.pull, selection)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, node)
	}
	info := map[string]any{"hasNextPage": end < len(pulls), "endCursor": strconv.Itoa(end)}
	return map[string]any{totalKey: len(pulls), "nodes": nodes, "pageInfo": info}, nil
}

// SearchQueries returns the search query strings of every recorded pull
// request search, for assertions about scoping.
func (s *Server) SearchQueries() []string {
	var out []string
	for _, r := range s.Requests() {
		for _, key := range []string{"q", "viewerQuery", "reviewerQuery"} {
			if q, ok := r.Variables[key].(string); ok {
				out = append(out, q)
			}
		}
	}
	return out
}

var searchTokenPattern = regexp.MustCompile(`[^\s"()]*"[^"]*"|[()]|[^\s()]+`)

// searchPulls evaluates an issue search query against every repository's
// pull requests, newest first. It understands the qualifiers gh uses (repo,
// is, type, state, author, assignee, label, base, head, draft,
// review-requested; "@me" is the viewer); other words must appear in the
// title or body, or any of them when the query uses OR. Parentheses are
// ignored. A query without repo: matches every repository, as a global
// GitHub search would. Call with the
// lock held.
func (s *Server) searchPulls(q string) []repoPull {
	var repos []string
	type filter struct{ key, value string }
	var filters []filter
	var words []string
	anyWord := false
	for _, token := range searchTokenPattern.FindAllString(q, -1) {
		if token == "OR" {
			anyWord = true
		}
		if token == "(" || token == ")" || token == "OR" || token == "AND" {
			continue
		}
		key, value, ok := strings.Cut(token, ":")
		if !ok || strings.HasPrefix(token, "\"") {
			words = append(words, strings.ToLower(strings.Trim(token, "\"")))
			continue
		}
		value = strings.Trim(value, "\"")
		if value == "@me" {
			value = s.Viewer
		}
		key = strings.ToLower(key)
		if key == "repo" {
			repos = append(repos, strings.ToLower(value))
			continue
		}
		filters = append(filters, filter{key, value})
	}
	var results []repoPull
	names := make([]string, 0, len(s.Repos))
	for name := range s.Repos {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if len(repos) > 0 && !slices.Contains(repos, name) {
			continue
		}
		repo := s.Repos[name]
	pulls:
		for _, p := range pullsNewestFirst(repo) {
			for _, f := range filters {
				if !pullMatches(p, f.key, f.value) {
					continue pulls
				}
			}
			text := strings.ToLower(p.Title + "\n" + p.Body)
			matched := 0
			for _, w := range words {
				if strings.Contains(text, w) {
					matched++
				}
			}
			if (anyWord && len(words) > 0 && matched == 0) || (!anyWord && matched < len(words)) {
				continue pulls
			}
			results = append(results, repoPull{repo, p})
		}
	}
	sort.SliceStable(results, func(i, j int) bool { return results[i].pull.CreatedAt.After(results[j].pull.CreatedAt) })
	return results
}

func pullMatches(p *Pull, key, value string) bool {
	switch key {
	case "is", "type":
		switch strings.ToLower(value) {
		case "pr", "pull-request":
			return true
		case "issue":
			return false
		case "open":
			return p.State == "OPEN"
		case "closed":
			return p.State != "OPEN"
		case "merged":
			return p.State == "MERGED"
		case "draft":
			return p.Draft
		}
	case "state":
		if strings.EqualFold(value, "open") {
			return p.State == "OPEN"
		}
		return p.State != "OPEN"
	case "author":
		return strings.EqualFold(p.Author, value) || strings.EqualFold("app/"+p.Author, value)
	case "assignee":
		return slices.ContainsFunc(p.Assignees, func(a string) bool { return strings.EqualFold(a, value) })
	case "label":
		return slices.ContainsFunc(p.Labels, func(l string) bool { return strings.EqualFold(l, value) })
	case "base":
		return p.Base == value
	case "head":
		return p.Head == value
	case "draft":
		return strconv.FormatBool(p.Draft) == value
	case "review-requested":
		return slices.ContainsFunc(p.ReviewRequests, func(r string) bool { return strings.EqualFold(r, value) })
	}
	return false
}
