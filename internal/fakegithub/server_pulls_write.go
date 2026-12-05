package fakegithub

// Owner: group G2 (pr-write). Handlers that read the state pull request
// writes act on, and that create and change pull requests and reviews.
//
// GraphQL operations use the names the GitHub provider sends (gh's own
// operation names where gh has one): PullRequestWriteByNumber,
// PullRequestWriteByHead, PullRequestWriteRepository,
// PullRequestWriteLabels, PullRequestWriteMilestones,
// PullRequestWriteReviews, PullRequestCreate, PullRequestCreateMetadata,
// PullRequestUpdate, PullRequestLabelsAdd, PullRequestLabelsRemove,
// PullRequestReplaceAssignees, PullRequestRequestReviewsByLogin,
// PullRequestReadyForReview, ConvertPullRequestToDraft,
// PullRequestReviewAdd, PullRequestMerge, PullRequestClose and
// PullRequestReopen. REST serves branch deletion and commit comparison.
//
// Errors mirror GitHub's wording where gh output or retry handling depends
// on it, such as "A pull request already exists for OWNER:BRANCH.".

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// RepoLabel is a label defined in a repository.
type RepoLabel struct {
	ID          string
	Name        string
	Color       string
	Description string
}

// RepoMilestone is a milestone of a repository.
type RepoMilestone struct {
	ID     string
	Number int
	Title  string
	// State is OPEN or CLOSED.
	State string
}

// OrgTeam is an organization team that can be asked for reviews.
type OrgTeam struct {
	ID   string
	Org  string
	Slug string
	Name string
}

// CompareCommit is a commit the compare endpoint returns.
type CompareCommit struct {
	SHA     string
	Message string
}

// pullWriteModel holds state only pull request writes use. It lives beside
// the shared model so that groups do not edit the same structs.
type pullWriteModel struct {
	labels     map[*Repo][]*RepoLabel
	milestones map[*Repo][]*RepoMilestone
	teams      map[string]*OrgTeam // lower-case "org/slug"
	compare    map[*Repo]map[string][]CompareCommit
}

var pullWriteModels = struct {
	sync.Mutex
	m map[*Server]*pullWriteModel
}{m: map[*Server]*pullWriteModel{}}

func (s *Server) pullWrite() *pullWriteModel {
	pullWriteModels.Lock()
	defer pullWriteModels.Unlock()
	m := pullWriteModels.m[s]
	if m == nil {
		m = &pullWriteModel{
			labels: map[*Repo][]*RepoLabel{}, milestones: map[*Repo][]*RepoMilestone{},
			teams: map[string]*OrgTeam{}, compare: map[*Repo]map[string][]CompareCommit{},
		}
		pullWriteModels.m[s] = m
		s.t.Cleanup(func() {
			pullWriteModels.Lock()
			delete(pullWriteModels.m, s)
			pullWriteModels.Unlock()
		})
	}
	return m
}

// DefineLabel adds a label to a repository. Call before requests start or
// with the lock held.
func (s *Server) DefineLabel(repo *Repo, name, color, description string) *RepoLabel {
	m := s.pullWrite()
	l := &RepoLabel{ID: fmt.Sprintf("LA_%d", s.NextID()), Name: name, Color: color, Description: description}
	m.labels[repo] = append(m.labels[repo], l)
	return l
}

// DefineMilestone adds an open milestone to a repository.
func (s *Server) DefineMilestone(repo *Repo, title string) *RepoMilestone {
	m := s.pullWrite()
	ms := &RepoMilestone{ID: fmt.Sprintf("MI_%d", s.NextID()), Number: len(m.milestones[repo]) + 1, Title: title, State: "OPEN"}
	m.milestones[repo] = append(m.milestones[repo], ms)
	return ms
}

// DefineTeam adds an organization team.
func (s *Server) DefineTeam(org, slug, name string) *OrgTeam {
	team := &OrgTeam{ID: fmt.Sprintf("T_%d", s.NextID()), Org: org, Slug: slug, Name: name}
	s.pullWrite().teams[strings.ToLower(org+"/"+slug)] = team
	return team
}

// SetCompare sets the commits the compare endpoint reports for base...head,
// oldest first.
func (s *Server) SetCompare(repo *Repo, base, head string, commits ...CompareCommit) {
	m := s.pullWrite()
	if m.compare[repo] == nil {
		m.compare[repo] = map[string][]CompareCommit{}
	}
	m.compare[repo][base+"..."+head] = commits
}

// AddCrossRepoPull adds an open pull request from a branch of owner's fork.
func (s *Server) AddCrossRepoPull(repo *Repo, owner, head, title, body string) *Pull {
	s.addActor(owner, "", "User")
	_, existed := repo.Branches[head]
	p := s.AddPull(repo, head, title, body)
	if !existed {
		delete(repo.Branches, head)
	}
	p.HeadOwner, p.HeadRepo, p.Author = owner, repo.Name, owner
	return p
}

func (s *Server) labelNamed(repo *Repo, name string) *RepoLabel {
	for _, l := range s.pullWrite().labels[repo] {
		if strings.EqualFold(l.Name, name) {
			return l
		}
	}
	return nil
}

func (s *Server) labelByID(repo *Repo, id string) *RepoLabel {
	for _, l := range s.pullWrite().labels[repo] {
		if l.ID == id {
			return l
		}
	}
	return nil
}

func (s *Server) milestoneByID(repo *Repo, id string) *RepoMilestone {
	for _, ms := range s.pullWrite().milestones[repo] {
		if ms.ID == id {
			return ms
		}
	}
	return nil
}

func (s *Server) repoByNodeID(id string) *Repo {
	for _, r := range s.Repos {
		if r.NodeID() == id {
			return r
		}
	}
	return nil
}

// pullByNodeID resolves "PR_<repository ID>_<number>".
func (s *Server) pullByNodeID(id string) (*Repo, *Pull) {
	var repoID int64
	var number int
	if _, err := fmt.Sscanf(id, "PR_%d_%d", &repoID, &number); err != nil {
		return nil, nil
	}
	for _, r := range s.Repos {
		if r.ID == repoID && r.Pulls[number] != nil {
			return r, r.Pulls[number]
		}
	}
	return nil, nil
}

func (s *Server) pullFromInput(input map[string]any, key, path string) (*Repo, *Pull, error) {
	id := stringVar(input, key)
	repo, p := s.pullByNodeID(id)
	if p == nil {
		return nil, nil, GraphQLErrors{{Type: "NOT_FOUND", Message: fmt.Sprintf("Could not resolve to a node with the global id of '%s'", id), Path: []any{path}}}
	}
	return repo, p, nil
}

func mutationError(path, message string) error {
	return GraphQLErrors{{Type: "UNPROCESSABLE", Message: message, Path: []any{path}}}
}

func pullNotFound(number int) error {
	return GraphQLErrors{{Type: "NOT_FOUND", Message: fmt.Sprintf("Could not resolve to a PullRequest with the number of %d.", number),
		Path: []any{"repository", "pullRequest"}}}
}

func stringVar(v map[string]any, name string) string {
	s, _ := v[name].(string)
	return s
}

func stringsVar(v map[string]any, name string) []string {
	items, _ := v[name].([]any)
	out := make([]string, 0, len(items))
	for _, item := range items {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func inputVar(v map[string]any) map[string]any {
	input, _ := v["input"].(map[string]any)
	if input == nil {
		input = map[string]any{}
	}
	return input
}

func (s *Server) actorNode(login string) any {
	u := s.User(login)
	if u == nil {
		return nil
	}
	node := map[string]any{"__typename": u.Type, "id": u.NodeID(), "login": u.Login}
	if u.Type != "Bot" {
		node["name"] = u.Name
	}
	return node
}

// PullWriteNode renders the pull request fields the provider's write reads
// request.
func (s *Server) PullWriteNode(repo *Repo, p *Pull) map[string]any {
	headOwner, headName := repo.Owner, repo.Name
	if p.HeadOwner != "" {
		headOwner = p.HeadOwner
	}
	if p.HeadRepo != "" {
		headName = p.HeadRepo
	}
	labels := []any{}
	for _, name := range p.Labels {
		node := map[string]any{"id": "LA_" + name, "name": name}
		if l := s.labelNamed(repo, name); l != nil {
			node = map[string]any{"id": l.ID, "name": l.Name}
		}
		labels = append(labels, node)
	}
	assignees := []any{}
	for _, login := range p.Assignees {
		if node := s.actorNode(login); node != nil {
			assignees = append(assignees, node)
		}
	}
	requests := []any{}
	for _, reviewer := range p.ReviewRequests {
		if org, slug, ok := strings.Cut(reviewer, "/"); ok {
			name := slug
			if team := s.pullWrite().teams[strings.ToLower(reviewer)]; team != nil {
				name = team.Name
			}
			requests = append(requests, map[string]any{"requestedReviewer": map[string]any{
				"__typename": "Team", "slug": slug, "name": name, "organization": map[string]any{"login": org}}})
		} else if node := s.actorNode(reviewer); node != nil {
			requests = append(requests, map[string]any{"requestedReviewer": node})
		}
	}
	var milestone, mergedBy any
	if p.Milestone != "" {
		milestone = map[string]any{"title": p.Milestone}
	}
	if p.MergedBy != "" {
		mergedBy = s.actorNode(p.MergedBy)
	}
	return map[string]any{
		"id": p.NodeID(repo), "number": p.Number, "title": p.Title, "body": p.Body, "state": p.State,
		"url": s.PullURL(repo, p), "isDraft": p.Draft, "author": s.actorNode(p.Author),
		"baseRefName": p.Base, "headRefName": p.Head, "headRefOid": p.HeadSHA,
		"headRepositoryOwner": map[string]any{"login": headOwner},
		"headRepository":      map[string]any{"nameWithOwner": headOwner + "/" + headName},
		"isCrossRepository":   p.IsCrossRepository(repo), "maintainerCanModify": p.MaintainerCanModify,
		"mergeable": p.Mergeable, "mergeStateStatus": p.MergeStateStatus,
		"labels": map[string]any{"nodes": labels}, "assignees": map[string]any{"nodes": assignees},
		"reviewRequests": map[string]any{"nodes": requests}, "milestone": milestone,
		"createdAt": Time(p.CreatedAt), "mergedAt": OptionalTime(p.MergedAt), "mergedBy": mergedBy,
	}
}

// ReviewWriteNode renders a review for the write reads.
func (s *Server) ReviewWriteNode(repo *Repo, p *Pull, r *Review) map[string]any {
	return map[string]any{
		"id": fmt.Sprintf("PRR_%d", r.ID), "author": s.actorNode(r.Author), "body": r.Body, "state": r.State,
		"submittedAt": Time(r.SubmittedAt), "commit": map[string]any{"oid": r.CommitSHA},
		"url": s.WebURL(fmt.Sprintf("%s/pull/%d#pullrequestreview-%d", repo.FullName(), p.Number, r.ID)),
	}
}

func reviewState(event string) (string, bool) {
	switch event {
	case "APPROVE":
		return "APPROVED", true
	case "REQUEST_CHANGES":
		return "CHANGES_REQUESTED", true
	case "COMMENT":
		return "COMMENTED", true
	}
	return "", false
}

// graphQLPage serves a connection page using the "first" and "after"
// variables (after is an opaque offset cursor) with pageInfo.
func graphQLPage(nodes []map[string]any, v map[string]any) map[string]any {
	first := 100
	if f, ok := v["first"].(float64); ok && f > 0 {
		first = int(f)
	}
	start := 0
	if after := stringVar(v, "after"); after != "" {
		start, _ = strconv.Atoi(after)
	}
	start = max(0, min(start, len(nodes)))
	end := min(start+first, len(nodes))
	page := nodes[start:end]
	if page == nil {
		page = []map[string]any{}
	}
	return map[string]any{"nodes": page, "pageInfo": map[string]any{"hasNextPage": end < len(nodes), "endCursor": strconv.Itoa(end)}}
}

func init() {
	registerPullWriteReads()
	registerPullWriteMutations()
	registerPullWriteREST()
}

func registerPullWriteReads() {
	HandleGraphQL("PullRequestWriteByNumber", func(s *Server, _ string, v map[string]any) (any, error) {
		repo, err := s.RepoFromVariables(v)
		if err != nil {
			return nil, err
		}
		number, _ := v["number"].(float64)
		p := repo.Pulls[int(number)]
		if p == nil {
			return map[string]any{"repository": map[string]any{"pullRequest": nil}}, pullNotFound(int(number))
		}
		return map[string]any{"repository": map[string]any{"pullRequest": s.PullWriteNode(repo, p)}}, nil
	})
	HandleGraphQL("PullRequestWriteByHead", func(s *Server, _ string, v map[string]any) (any, error) {
		repo, err := s.RepoFromVariables(v)
		if err != nil {
			return nil, err
		}
		head, states := stringVar(v, "headRefName"), stringsVar(v, "states")
		var pulls []*Pull
		for _, p := range repo.Pulls {
			if p.Head == head && (len(states) == 0 || slices.Contains(states, p.State)) {
				pulls = append(pulls, p)
			}
		}
		slices.SortFunc(pulls, func(a, b *Pull) int { return b.Number - a.Number })
		nodes := []any{}
		for i, p := range pulls {
			if i == 30 {
				break
			}
			nodes = append(nodes, s.PullWriteNode(repo, p))
		}
		return map[string]any{"repository": map[string]any{
			"pullRequests":     map[string]any{"nodes": nodes},
			"defaultBranchRef": map[string]any{"name": repo.DefaultBranch},
		}}, nil
	})
	HandleGraphQL("PullRequestWriteRepository", func(s *Server, _ string, v map[string]any) (any, error) {
		repo, err := s.RepoFromVariables(v)
		if err != nil {
			return nil, err
		}
		return map[string]any{"repository": map[string]any{"id": repo.NodeID(), "defaultBranchRef": map[string]any{"name": repo.DefaultBranch}}}, nil
	})
	HandleGraphQL("PullRequestWriteLabels", func(s *Server, _ string, v map[string]any) (any, error) {
		repo, err := s.RepoFromVariables(v)
		if err != nil {
			return nil, err
		}
		var nodes []map[string]any
		for _, l := range s.pullWrite().labels[repo] {
			nodes = append(nodes, map[string]any{"id": l.ID, "name": l.Name})
		}
		return map[string]any{"repository": map[string]any{"labels": graphQLPage(nodes, v)}}, nil
	})
	HandleGraphQL("PullRequestWriteMilestones", func(s *Server, _ string, v map[string]any) (any, error) {
		repo, err := s.RepoFromVariables(v)
		if err != nil {
			return nil, err
		}
		var nodes []map[string]any
		for _, ms := range s.pullWrite().milestones[repo] {
			if ms.State == "OPEN" {
				nodes = append(nodes, map[string]any{"id": ms.ID, "title": ms.Title})
			}
		}
		return map[string]any{"repository": map[string]any{"milestones": graphQLPage(nodes, v)}}, nil
	})
	HandleGraphQL("PullRequestWriteReviews", func(s *Server, _ string, v map[string]any) (any, error) {
		repo, err := s.RepoFromVariables(v)
		if err != nil {
			return nil, err
		}
		number, _ := v["number"].(float64)
		p := repo.Pulls[int(number)]
		if p == nil {
			return nil, pullNotFound(int(number))
		}
		var nodes []map[string]any
		for _, r := range repo.Reviews[p.Number] {
			nodes = append(nodes, s.ReviewWriteNode(repo, p, r))
		}
		return map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"reviews": graphQLPage(nodes, v)}}}, nil
	})
}

func registerPullWriteMutations() {
	HandleGraphQL("PullRequestCreate", createPull)
	HandleGraphQL("PullRequestCreateMetadata", updatePull)
	HandleGraphQL("PullRequestUpdate", updatePull)
	HandleGraphQL("PullRequestLabelsAdd", changeLabels("addLabelsToLabelable", true))
	HandleGraphQL("PullRequestLabelsRemove", changeLabels("removeLabelsFromLabelable", false))
	HandleGraphQL("PullRequestReplaceAssignees", replaceAssignees)
	HandleGraphQL("PullRequestRequestReviewsByLogin", requestReviews)
	HandleGraphQL("PullRequestReadyForReview", setDraft("markPullRequestReadyForReview", false))
	HandleGraphQL("ConvertPullRequestToDraft", setDraft("convertPullRequestToDraft", true))
	HandleGraphQL("PullRequestReviewAdd", addReview)
	HandleGraphQL("PullRequestMerge", mergePull)
	HandleGraphQL("PullRequestClose", setPullState("closePullRequest", "OPEN", "CLOSED"))
	HandleGraphQL("PullRequestReopen", setPullState("reopenPullRequest", "CLOSED", "OPEN"))
}

func createPull(s *Server, _ string, v map[string]any) (any, error) {
	input := inputVar(v)
	repo := s.repoByNodeID(stringVar(input, "repositoryId"))
	if repo == nil {
		return nil, GraphQLErrors{{Type: "NOT_FOUND", Message: "Could not resolve to a node with the global id of '" + stringVar(input, "repositoryId") + "'", Path: []any{"createPullRequest"}}}
	}
	base, head := stringVar(input, "baseRefName"), stringVar(input, "headRefName")
	if owner, branch, ok := strings.Cut(head, ":"); ok {
		if !strings.EqualFold(owner, repo.Owner) {
			return nil, mutationError("createPullRequest", "Head repository could not be resolved")
		}
		head = branch
	}
	var problems []string
	if _, ok := repo.Branches[head]; !ok {
		problems = append(problems, "Head sha can't be blank", "Head ref must be a branch")
	}
	if _, ok := repo.Branches[base]; !ok {
		problems = append(problems, "Base sha can't be blank", "Base ref must be a branch")
	}
	if len(problems) == 0 && repo.Branches[base] == repo.Branches[head] {
		problems = append(problems, fmt.Sprintf("No commits between %s and %s", base, head))
	}
	if len(problems) > 0 {
		return nil, mutationError("createPullRequest", strings.Join(problems, ", "))
	}
	for _, p := range repo.Pulls {
		if p.State == "OPEN" && p.Head == head && p.Base == base && !p.IsCrossRepository(repo) {
			return nil, mutationError("createPullRequest", fmt.Sprintf("A pull request already exists for %s:%s.", repo.Owner, head))
		}
	}
	if strings.TrimSpace(stringVar(input, "title")) == "" {
		return nil, mutationError("createPullRequest", "Title can't be blank")
	}
	now := s.Tick()
	draft, _ := input["draft"].(bool)
	modify, ok := input["maintainerCanModify"].(bool)
	if !ok {
		modify = true
	}
	p := &Pull{
		Number: repo.NextNumber(), Title: stringVar(input, "title"), Body: stringVar(input, "body"),
		Author: s.Viewer, State: "OPEN", Draft: draft, Base: base, Head: head,
		HeadSHA: repo.Branches[head], BaseSHA: repo.Branches[base],
		Mergeable: "MERGEABLE", MergeStateStatus: "CLEAN", MaintainerCanModify: modify, CreatedAt: now, UpdatedAt: now,
	}
	repo.Pulls[p.Number] = p
	return map[string]any{"createPullRequest": map[string]any{"pullRequest": s.PullWriteNode(repo, p)}}, nil
}

func updatePull(s *Server, _ string, v map[string]any) (any, error) {
	const path = "updatePullRequest"
	input := inputVar(v)
	repo, p, err := s.pullFromInput(input, "pullRequestId", path)
	if err != nil {
		return nil, err
	}
	if base, ok := input["baseRefName"].(string); ok {
		if _, exists := repo.Branches[base]; !exists {
			return nil, mutationError(path, "Proposed base branch '"+base+"' was not found")
		}
	}
	var labels []string
	if ids, ok := input["labelIds"].([]any); ok {
		labels = []string{}
		for _, id := range ids {
			l := s.labelByID(repo, fmt.Sprint(id))
			if l == nil {
				return nil, GraphQLErrors{{Type: "NOT_FOUND", Message: fmt.Sprintf("Could not resolve to a node with the global id of '%v'", id), Path: []any{path}}}
			}
			labels = append(labels, l.Name)
		}
	}
	milestone, milestoneSet := p.Milestone, false
	if value, ok := input["milestoneId"]; ok {
		milestoneSet = true
		if value == nil || value == "" {
			milestone = ""
		} else if ms := s.milestoneByID(repo, fmt.Sprint(value)); ms != nil {
			milestone = ms.Title
		} else {
			return nil, GraphQLErrors{{Type: "NOT_FOUND", Message: fmt.Sprintf("Could not resolve to a node with the global id of '%v'", value), Path: []any{path}}}
		}
	}
	if title, ok := input["title"].(string); ok {
		p.Title = title
	}
	if body, ok := input["body"].(string); ok {
		p.Body = body
	}
	if base, ok := input["baseRefName"].(string); ok {
		p.Base = base
	}
	if labels != nil {
		p.Labels = labels
	}
	if milestoneSet {
		p.Milestone = milestone
	}
	p.UpdatedAt = s.Tick()
	return map[string]any{path: map[string]any{"pullRequest": map[string]any{"id": p.NodeID(repo)}}}, nil
}

func changeLabels(path string, add bool) GraphQLHandler {
	return func(s *Server, _ string, v map[string]any) (any, error) {
		input := inputVar(v)
		repo, p, err := s.pullFromInput(input, "labelableId", path)
		if err != nil {
			return nil, err
		}
		for _, id := range stringsVar(input, "labelIds") {
			l := s.labelByID(repo, id)
			if l == nil {
				return nil, GraphQLErrors{{Type: "NOT_FOUND", Message: "Could not resolve to a node with the global id of '" + id + "'", Path: []any{path}}}
			}
			has := slices.ContainsFunc(p.Labels, func(n string) bool { return strings.EqualFold(n, l.Name) })
			if add && !has {
				p.Labels = append(p.Labels, l.Name)
			} else if !add {
				p.Labels = slices.DeleteFunc(p.Labels, func(n string) bool { return strings.EqualFold(n, l.Name) })
			}
		}
		p.UpdatedAt = s.Tick()
		return map[string]any{path: map[string]any{"clientMutationId": nil}}, nil
	}
}

func replaceAssignees(s *Server, _ string, v map[string]any) (any, error) {
	const path = "replaceActorsForAssignable"
	input := inputVar(v)
	_, p, err := s.pullFromInput(input, "assignableId", path)
	if err != nil {
		return nil, err
	}
	logins := []string{}
	for _, login := range stringsVar(input, "actorLogins") {
		u := s.User(login)
		if u == nil {
			return nil, mutationError(path, fmt.Sprintf("Could not resolve to a User with the login of '%s'.", login))
		}
		logins = append(logins, u.Login)
	}
	p.Assignees = logins
	p.UpdatedAt = s.Tick()
	return map[string]any{path: map[string]any{"clientMutationId": nil}}, nil
}

func requestReviews(s *Server, _ string, v map[string]any) (any, error) {
	const path = "requestReviewsByLogin"
	input := inputVar(v)
	_, p, err := s.pullFromInput(input, "pullRequestId", path)
	if err != nil {
		return nil, err
	}
	requested := []string{}
	for _, login := range append(stringsVar(input, "userLogins"), stringsVar(input, "botLogins")...) {
		u := s.User(login)
		if u == nil {
			return nil, mutationError(path, fmt.Sprintf("Could not resolve to a User with the login of '%s'.", login))
		}
		if strings.EqualFold(u.Login, p.Author) {
			return nil, mutationError(path, "Review cannot be requested from pull request author.")
		}
		requested = append(requested, u.Login)
	}
	for _, slug := range stringsVar(input, "teamSlugs") {
		team := s.pullWrite().teams[strings.ToLower(slug)]
		if team == nil {
			return nil, mutationError(path, fmt.Sprintf("Could not resolve to a Team with the slug of '%s'.", slug))
		}
		requested = append(requested, team.Org+"/"+team.Slug)
	}
	if union, _ := input["union"].(bool); union {
		for _, r := range requested {
			if !slices.ContainsFunc(p.ReviewRequests, func(have string) bool { return strings.EqualFold(have, r) }) {
				p.ReviewRequests = append(p.ReviewRequests, r)
			}
		}
	} else {
		p.ReviewRequests = requested
	}
	p.UpdatedAt = s.Tick()
	return map[string]any{path: map[string]any{"clientMutationId": nil}}, nil
}

func setDraft(path string, draft bool) GraphQLHandler {
	return func(s *Server, _ string, v map[string]any) (any, error) {
		repo, p, err := s.pullFromInput(inputVar(v), "pullRequestId", path)
		if err != nil {
			return nil, err
		}
		if p.State != "OPEN" {
			return nil, mutationError(path, "Pull request is closed")
		}
		p.Draft = draft
		p.UpdatedAt = s.Tick()
		return map[string]any{path: map[string]any{"pullRequest": map[string]any{"id": p.NodeID(repo)}}}, nil
	}
}

func addReview(s *Server, _ string, v map[string]any) (any, error) {
	const path = "addPullRequestReview"
	input := inputVar(v)
	repo, p, err := s.pullFromInput(input, "pullRequestId", path)
	if err != nil {
		return nil, err
	}
	state, ok := reviewState(stringVar(input, "event"))
	if !ok {
		return nil, mutationError(path, "Invalid review event")
	}
	body := stringVar(input, "body")
	switch {
	case strings.EqualFold(p.Author, s.Viewer) && state == "APPROVED":
		return nil, mutationError(path, "Review Can not approve your own pull request")
	case strings.EqualFold(p.Author, s.Viewer) && state == "CHANGES_REQUESTED":
		return nil, mutationError(path, "Review Can not request changes on your own pull request")
	case state != "APPROVED" && strings.TrimSpace(body) == "":
		return nil, mutationError(path, "Review body can't be blank")
	}
	commit := stringVar(input, "commitOID")
	if commit == "" {
		commit = p.HeadSHA
	}
	r := &Review{ID: s.NextID(), Author: s.Viewer, Body: body, State: state, CommitSHA: commit, SubmittedAt: s.Tick()}
	repo.Reviews[p.Number] = append(repo.Reviews[p.Number], r)
	return map[string]any{path: map[string]any{"pullRequestReview": s.ReviewWriteNode(repo, p, r)}}, nil
}

func mergePull(s *Server, _ string, v map[string]any) (any, error) {
	const path = "mergePullRequest"
	input := inputVar(v)
	repo, p, err := s.pullFromInput(input, "pullRequestId", path)
	if err != nil {
		return nil, err
	}
	switch {
	case p.State == "MERGED":
		return nil, mutationError(path, "Pull request is already merged")
	case p.State != "OPEN":
		return nil, mutationError(path, "Pull request is closed")
	case p.Draft:
		return nil, mutationError(path, "Pull request is in draft state")
	case p.Mergeable == "CONFLICTING" || p.MergeStateStatus == "DIRTY" || p.MergeStateStatus == "BLOCKED":
		return nil, mutationError(path, "Pull Request is not mergeable")
	}
	if expected := stringVar(input, "expectedHeadOid"); expected != "" && expected != p.HeadSHA {
		return nil, mutationError(path, "Head branch was modified. Review and try the merge again.")
	}
	switch stringVar(input, "mergeMethod") {
	case "MERGE", "SQUASH", "REBASE":
	default:
		return nil, mutationError(path, "Invalid merge method")
	}
	now := s.Tick()
	sha := fmt.Sprintf("%040x", s.NextID())
	p.State, p.MergedAt, p.MergedBy, p.MergeCommitSHA = "MERGED", &now, s.Viewer, sha
	p.ClosedAt, p.UpdatedAt = &now, now
	repo.Branches[p.Base] = sha
	return map[string]any{path: map[string]any{"pullRequest": map[string]any{
		"id": p.NodeID(repo), "state": p.State, "mergeCommit": map[string]any{"oid": sha}}}}, nil
}

func setPullState(path, from, to string) GraphQLHandler {
	return func(s *Server, _ string, v map[string]any) (any, error) {
		repo, p, err := s.pullFromInput(inputVar(v), "pullRequestId", path)
		if err != nil {
			return nil, err
		}
		if p.State == "MERGED" {
			return nil, mutationError(path, "Pull request is already merged")
		}
		if p.State == from {
			now := s.Tick()
			p.State, p.UpdatedAt, p.ClosedAt = to, now, nil
			if to == "CLOSED" {
				p.ClosedAt = &now
			}
		}
		return map[string]any{path: map[string]any{"pullRequest": map[string]any{"id": p.NodeID(repo)}}}, nil
	}
}

func registerPullWriteREST() {
	HandleREST("DELETE /repos/{owner}/{repo}/git/refs/{ref...}", func(s *Server, w http.ResponseWriter, r *http.Request) {
		repo := s.repoFromPath(w, r)
		if repo == nil {
			return
		}
		branch, ok := strings.CutPrefix(r.PathValue("ref"), "heads/")
		if _, exists := repo.Branches[branch]; !ok || !exists {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"message": "Reference does not exist"})
			return
		}
		delete(repo.Branches, branch)
		s.Tick()
		w.WriteHeader(http.StatusNoContent)
	})
	HandleREST("GET /repos/{owner}/{repo}/compare/{basehead}", func(s *Server, w http.ResponseWriter, r *http.Request) {
		repo := s.repoFromPath(w, r)
		if repo == nil {
			return
		}
		base, head, ok := strings.Cut(r.PathValue("basehead"), "...")
		_, baseOK := repo.Branches[base]
		_, headOK := repo.Branches[head]
		if !ok || !baseOK || !headOK {
			NotFound(w)
			return
		}
		commits := []map[string]any{}
		parent := repo.Branches[base]
		for _, c := range s.pullWrite().compare[repo][base+"..."+head] {
			commits = append(commits, map[string]any{
				"sha": c.SHA, "commit": map[string]any{"message": c.Message,
					"author": map[string]any{"name": "Mona Lisa Octocat", "email": "mona@example.com", "date": Time(s.now)}},
				"parents": []map[string]any{{"sha": parent}},
			})
			parent = c.SHA
		}
		status := "ahead"
		if len(commits) == 0 {
			status = "identical"
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": status, "ahead_by": len(commits), "total_commits": len(commits), "commits": commits})
	})
}
