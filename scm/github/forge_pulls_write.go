package github

// Owner: group G2 (pr-write). Pull request writes use GitHub's GraphQL
// mutations, as GitHub CLI v2.106.1 does (MIT License, Copyright (c) 2019
// GitHub Inc., github.com/cli/cli api/queries_pr.go and
// pkg/cmd/pr/shared), so errors read like gh's ("GraphQL: message (path)").
// Branch deletion and commit comparison use REST.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
)

// pullTargetFields selects what scm.PullRequestTarget holds.
const pullTargetFields = `id number title body state url isDraft createdAt
	author { __typename login ... on User { id name } ... on Bot { id } }
	baseRefName headRefName headRefOid
	headRepositoryOwner { login } headRepository { nameWithOwner }
	isCrossRepository maintainerCanModify mergeable mergeStateStatus
	labels(first: 100) { nodes { id name } }
	assignees(first: 100) { nodes { login } }
	reviewRequests(first: 100) { nodes { requestedReviewer { __typename ... on User { login } ... on Bot { login } ... on Team { slug organization { login } } } } }
	milestone { title }
	mergedAt mergedBy { login }
	closedAt timelineItems(itemTypes: [CLOSED_EVENT], last: 1) { nodes { ... on ClosedEvent { actor { login } } } }`

const reviewFields = `id author { login } body state submittedAt commit { oid } url`

// maxConnectionPages bounds paginated metadata reads (100 items a page).
const maxConnectionPages = 50

type gqlPull struct {
	ID                  string    `json:"id"`
	Number              int       `json:"number"`
	Title               string    `json:"title"`
	Body                string    `json:"body"`
	State               string    `json:"state"`
	URL                 string    `json:"url"`
	IsDraft             bool      `json:"isDraft"`
	CreatedAt           time.Time `json:"createdAt"`
	Author              *gqlActor `json:"author"`
	BaseRefName         string    `json:"baseRefName"`
	HeadRefName         string    `json:"headRefName"`
	HeadRefOid          string    `json:"headRefOid"`
	HeadRepositoryOwner *gqlActor `json:"headRepositoryOwner"`
	HeadRepository      *struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"headRepository"`
	IsCrossRepository   bool   `json:"isCrossRepository"`
	MaintainerCanModify bool   `json:"maintainerCanModify"`
	Mergeable           string `json:"mergeable"`
	MergeStateStatus    string `json:"mergeStateStatus"`
	Labels              struct {
		Nodes []struct {
			Name string `json:"name"`
		} `json:"nodes"`
	} `json:"labels"`
	Assignees struct {
		Nodes []gqlActor `json:"nodes"`
	} `json:"assignees"`
	ReviewRequests struct {
		Nodes []struct {
			RequestedReviewer *struct {
				Typename     string    `json:"__typename"`
				Login        string    `json:"login"`
				Slug         string    `json:"slug"`
				Organization *gqlActor `json:"organization"`
			} `json:"requestedReviewer"`
		} `json:"nodes"`
	} `json:"reviewRequests"`
	Milestone *struct {
		Title string `json:"title"`
	} `json:"milestone"`
	MergedAt      *time.Time `json:"mergedAt"`
	MergedBy      *gqlActor  `json:"mergedBy"`
	ClosedAt      *time.Time `json:"closedAt"`
	TimelineItems struct {
		Nodes []struct {
			Actor *gqlActor `json:"actor"`
		} `json:"nodes"`
	} `json:"timelineItems"`
}

func (g *gqlPull) target() *scm.PullRequestTarget {
	t := &scm.PullRequestTarget{
		ID: g.ID, Number: g.Number, Title: g.Title, Body: g.Body, State: g.State, URL: g.URL, IsDraft: g.IsDraft,
		BaseRefName: g.BaseRefName, HeadRefName: g.HeadRefName, HeadRefOid: g.HeadRefOid,
		IsCrossRepository: g.IsCrossRepository, MaintainerCanModify: g.MaintainerCanModify,
		Mergeable: g.Mergeable, MergeStateStatus: g.MergeStateStatus, CreatedAt: g.CreatedAt, MergedAt: g.MergedAt,
	}
	if g.Author != nil {
		t.Author = scm.Actor{ID: g.Author.ID, Login: g.Author.Login, Name: g.Author.Name, IsBot: g.Author.Typename == "Bot", Type: g.Author.Typename}
	}
	if g.HeadRepositoryOwner != nil {
		t.HeadRepositoryOwner = g.HeadRepositoryOwner.Login
	}
	if g.HeadRepository != nil {
		t.HeadRepository = g.HeadRepository.NameWithOwner
	}
	for _, l := range g.Labels.Nodes {
		t.Labels = append(t.Labels, l.Name)
	}
	for _, a := range g.Assignees.Nodes {
		t.Assignees = append(t.Assignees, a.Login)
	}
	for _, r := range g.ReviewRequests.Nodes {
		switch reviewer := r.RequestedReviewer; {
		case reviewer == nil:
		case reviewer.Typename == "Team" && reviewer.Organization != nil:
			t.ReviewRequests = append(t.ReviewRequests, reviewer.Organization.Login+"/"+reviewer.Slug)
		case reviewer.Login != "":
			t.ReviewRequests = append(t.ReviewRequests, reviewer.Login)
		}
	}
	if g.Milestone != nil {
		t.Milestone = g.Milestone.Title
	}
	if g.MergedBy != nil {
		t.MergedBy = g.MergedBy.Login
	}
	if g.State == "CLOSED" {
		t.ClosedAt = g.ClosedAt
		if n := len(g.TimelineItems.Nodes); n > 0 && g.TimelineItems.Nodes[n-1].Actor != nil {
			t.ClosedBy = g.TimelineItems.Nodes[n-1].Actor.Login
		}
	}
	return t
}

type gqlReview struct {
	ID          string    `json:"id"`
	Author      *gqlActor `json:"author"`
	Body        string    `json:"body"`
	State       string    `json:"state"`
	SubmittedAt time.Time `json:"submittedAt"`
	Commit      *struct {
		OID string `json:"oid"`
	} `json:"commit"`
	URL string `json:"url"`
}

func (r gqlReview) record() scm.ReviewRecord {
	out := scm.ReviewRecord{ID: r.ID, Body: r.Body, State: r.State, SubmittedAt: r.SubmittedAt, URL: r.URL}
	if r.Author != nil {
		out.Author = r.Author.Login
	}
	if r.Commit != nil {
		out.CommitOID = r.Commit.OID
	}
	return out
}

// multiError keeps the first error's text while matching others with
// errors.Is, such as scm.ErrAlreadyExists or fs.ErrNotExist.
type multiError struct {
	err  error
	also error
}

func (e *multiError) Error() string   { return e.err.Error() }
func (e *multiError) Unwrap() []error { return []error{e.err, e.also} }

// wrapMetadata prefixes a metadata resolution error as gh does, keeping
// it recognizable as scm.ErrUnknownMetadata.
func wrapMetadata(prefix string, err error) error {
	if errors.Is(err, scm.ErrUnknownMetadata) {
		return &multiError{errors.New(prefix + err.Error()), scm.ErrUnknownMetadata}
	}
	return err
}

func repoVariables(repo string) (map[string]any, error) {
	owner, name, err := splitRepo(repo)
	if err != nil {
		return nil, err
	}
	return map[string]any{"owner": owner, "repo": name}, nil
}

// PullRequestTarget implements scm.PullRequestWriter.
func (p *Provider) PullRequestTarget(ctx context.Context, repo string, number int) (*scm.PullRequestTarget, error) {
	variables, err := repoVariables(repo)
	if err != nil {
		return nil, err
	}
	if number <= 0 {
		return nil, errors.New("pull request number must be positive")
	}
	variables["number"] = number
	var data struct {
		Repository struct {
			PullRequest *gqlPull `json:"pullRequest"`
		} `json:"repository"`
	}
	query := `query PullRequestWriteByNumber($owner: String!, $repo: String!, $number: Int!) {
	repository(owner: $owner, name: $repo) { pullRequest(number: $number) { ` + pullTargetFields + ` } }
}`
	if err := p.graphQL(ctx, query, variables, &data); err != nil {
		return nil, err
	}
	if data.Repository.PullRequest == nil {
		return nil, fmt.Errorf("pull request #%d not found: %w", number, fs.ErrNotExist)
	}
	return data.Repository.PullRequest.target(), nil
}

// PullRequestTargetsForHead implements scm.PullRequestWriter.
func (p *Provider) PullRequestTargetsForHead(ctx context.Context, repo, branch string, states []string) (*scm.PullRequestTargets, error) {
	variables, err := repoVariables(repo)
	if err != nil {
		return nil, err
	}
	variables["headRefName"] = branch
	if len(states) > 0 {
		variables["states"] = states
	}
	var data struct {
		Repository struct {
			PullRequests struct {
				Nodes []gqlPull `json:"nodes"`
			} `json:"pullRequests"`
			DefaultBranchRef *struct {
				Name string `json:"name"`
			} `json:"defaultBranchRef"`
		} `json:"repository"`
	}
	query := `query PullRequestWriteByHead($owner: String!, $repo: String!, $headRefName: String!, $states: [PullRequestState!]) {
	repository(owner: $owner, name: $repo) {
		pullRequests(headRefName: $headRefName, states: $states, first: 30, orderBy: { field: CREATED_AT, direction: DESC }) { nodes { ` + pullTargetFields + ` } }
		defaultBranchRef { name }
	}
}`
	if err := p.graphQL(ctx, query, variables, &data); err != nil {
		return nil, err
	}
	out := &scm.PullRequestTargets{}
	if data.Repository.DefaultBranchRef != nil {
		out.DefaultBranch = data.Repository.DefaultBranchRef.Name
	}
	for i := range data.Repository.PullRequests.Nodes {
		out.PullRequests = append(out.PullRequests, *data.Repository.PullRequests.Nodes[i].target())
	}
	return out, nil
}

// CompareCommits implements scm.PullRequestWriter with the REST compare
// endpoint, which lists at most 250 commits.
func (p *Provider) CompareCommits(ctx context.Context, repo, base, head string, limit int) ([]scm.Commit, error) {
	endpoint, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	if base == "" || head == "" {
		return nil, errors.New("compare needs a base and a head")
	}
	var result struct {
		Commits []struct {
			SHA    string `json:"sha"`
			Commit struct {
				Message string `json:"message"`
				Author  struct {
					Name  string    `json:"name"`
					Email string    `json:"email"`
					Date  time.Time `json:"date"`
				} `json:"author"`
			} `json:"commit"`
			Parents []object `json:"parents"`
		} `json:"commits"`
	}
	target := endpoint + "/compare/" + url.PathEscape(base) + "..." + url.PathEscape(head)
	if _, err := p.api(ctx, http.MethodGet, target, url.Values{"per_page": {"250"}}, nil, &result); err != nil {
		return nil, err
	}
	var commits []scm.Commit
	for _, c := range result.Commits {
		parents := make([]string, 0, len(c.Parents))
		for _, parent := range c.Parents {
			parents = append(parents, parent.SHA)
		}
		commits = append(commits, scm.Commit{ID: c.SHA, Message: c.Commit.Message, Parents: parents,
			Author: scm.Signature{Name: c.Commit.Author.Name, Email: c.Commit.Author.Email, When: c.Commit.Author.Date}})
		if limit > 0 && len(commits) == limit {
			break
		}
	}
	return commits, nil
}

// repositoryNode returns the repository's node ID and default branch.
func (p *Provider) repositoryNode(ctx context.Context, repo string) (string, string, error) {
	variables, err := repoVariables(repo)
	if err != nil {
		return "", "", err
	}
	var data struct {
		Repository struct {
			ID               string `json:"id"`
			DefaultBranchRef *struct {
				Name string `json:"name"`
			} `json:"defaultBranchRef"`
		} `json:"repository"`
	}
	query := `query PullRequestWriteRepository($owner: String!, $repo: String!) {
	repository(owner: $owner, name: $repo) { id defaultBranchRef { name } }
}`
	if err := p.graphQL(ctx, query, variables, &data); err != nil {
		return "", "", err
	}
	if data.Repository.ID == "" {
		return "", "", fmt.Errorf("repository %s not found: %w", repo, fs.ErrNotExist)
	}
	branch := ""
	if data.Repository.DefaultBranchRef != nil {
		branch = data.Repository.DefaultBranchRef.Name
	}
	return data.Repository.ID, branch, nil
}

type namedNode struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Title string `json:"title"`
}

// listNodes pages through a repository connection (labels or milestones).
func (p *Provider) listNodes(ctx context.Context, repo, operation, connection, arguments string) ([]namedNode, error) {
	variables, err := repoVariables(repo)
	if err != nil {
		return nil, err
	}
	variables["first"] = 100
	query := fmt.Sprintf(`query %s($owner: String!, $repo: String!, $first: Int!, $after: String) {
	repository(owner: $owner, name: $repo) { %s(first: $first, after: $after%s) { nodes { id name: %s } pageInfo { hasNextPage endCursor } } }
}`, operation, connection, arguments, map[string]string{"labels": "name", "milestones": "title"}[connection])
	var nodes []namedNode
	for range maxConnectionPages {
		var data struct {
			Repository map[string]struct {
				Nodes    []namedNode `json:"nodes"`
				PageInfo pageInfo    `json:"pageInfo"`
			} `json:"repository"`
		}
		if err := p.graphQL(ctx, query, variables, &data); err != nil {
			return nil, err
		}
		page := data.Repository[connection]
		for _, n := range page.Nodes {
			if n.Name == "" {
				n.Name = n.Title
			}
			nodes = append(nodes, n)
		}
		if !page.PageInfo.HasNextPage || page.PageInfo.EndCursor == "" {
			return nodes, nil
		}
		variables["after"] = page.PageInfo.EndCursor
	}
	return nodes, nil
}

// labelIDs maps label names to node IDs case-insensitively, failing with
// gh's "'NAME' not found".
func (p *Provider) labelIDs(ctx context.Context, repo string, names ...[]string) ([][]string, error) {
	total := 0
	for _, list := range names {
		total += len(list)
	}
	out := make([][]string, len(names))
	if total == 0 {
		return out, nil
	}
	labels, err := p.listNodes(ctx, repo, "PullRequestWriteLabels", "labels", ", orderBy: { field: NAME, direction: ASC }")
	if err != nil {
		return nil, err
	}
	for i, list := range names {
		for _, name := range list {
			index := slices.IndexFunc(labels, func(l namedNode) bool { return strings.EqualFold(l.Name, name) })
			if index < 0 {
				return nil, &multiError{fmt.Errorf("'%s' not found", name), scm.ErrUnknownMetadata}
			}
			out[i] = append(out[i], labels[index].ID)
		}
	}
	return out, nil
}

// milestoneID maps an open milestone title to its node ID.
func (p *Provider) milestoneID(ctx context.Context, repo, title string) (string, error) {
	milestones, err := p.listNodes(ctx, repo, "PullRequestWriteMilestones", "milestones", ", states: [OPEN]")
	if err != nil {
		return "", err
	}
	for _, m := range milestones {
		if strings.EqualFold(m.Name, title) {
			return m.ID, nil
		}
	}
	return "", &multiError{fmt.Errorf("'%s' not found", title), scm.ErrUnknownMetadata}
}

func (p *Provider) mutate(ctx context.Context, operation, inputType, field, selection string, input map[string]any, out any) error {
	query := fmt.Sprintf("mutation %s($input: %s!) {\n\t%s(input: $input) { %s }\n}", operation, inputType, field, selection)
	return p.graphQL(ctx, query, map[string]any{"input": input}, out)
}

// pullID returns the pull request's node ID, looking it up when the
// reference does not carry one.
func (p *Provider) pullID(ctx context.Context, repo string, pr scm.PullRequestRef) (string, error) {
	if pr.ID != "" {
		return pr.ID, nil
	}
	target, err := p.PullRequestTarget(ctx, repo, pr.Number)
	if err != nil {
		return "", err
	}
	return target.ID, nil
}

// splitReviewers separates "org/slug" teams from user logins.
func splitReviewers(reviewers []string) (users, teams []string) {
	users, teams = []string{}, []string{}
	for _, r := range reviewers {
		if strings.ContainsRune(r, '/') {
			teams = append(teams, r)
		} else if r != "" {
			users = append(users, r)
		}
	}
	return users, teams
}

func (p *Provider) requestReviews(ctx context.Context, id string, reviewers []string, union bool) error {
	users, teams := splitReviewers(reviewers)
	if union && len(users) == 0 && len(teams) == 0 {
		return nil
	}
	input := map[string]any{"pullRequestId": id, "userLogins": users, "teamSlugs": teams, "union": union}
	return p.mutate(ctx, "PullRequestRequestReviewsByLogin", "RequestReviewsByLoginInput", "requestReviewsByLogin", "clientMutationId", input, nil)
}

func (p *Provider) replaceAssignees(ctx context.Context, id string, logins []string) error {
	input := map[string]any{"assignableId": id, "actorLogins": append([]string{}, logins...)}
	return p.mutate(ctx, "PullRequestReplaceAssignees", "ReplaceActorsForAssignableInput", "replaceActorsForAssignable", "clientMutationId", input, nil)
}

// CreatePullRequest implements scm.PullRequestWriter. Like gh, it resolves
// labels and the milestone first, creates the pull request, then applies
// metadata. When the pull request was created but applying metadata failed,
// it returns both the pull request and the error.
func (p *Provider) CreatePullRequest(ctx context.Context, repo string, in scm.PullRequestCreate) (*scm.PullRequestTarget, error) {
	repoID, _, err := p.repositoryNode(ctx, repo)
	if err != nil {
		return nil, err
	}
	ids, err := p.labelIDs(ctx, repo, in.Labels)
	if err != nil {
		return nil, wrapMetadata("could not add label: ", err)
	}
	var milestone string
	if in.Milestone != "" {
		if milestone, err = p.milestoneID(ctx, repo, in.Milestone); err != nil {
			return nil, wrapMetadata("could not add to milestone '"+in.Milestone+"': ", err)
		}
	}
	input := map[string]any{
		"repositoryId": repoID, "title": in.Title, "body": in.Body, "draft": in.Draft,
		"baseRefName": in.Base, "headRefName": in.Head, "maintainerCanModify": in.MaintainerCanModify,
	}
	var data struct {
		CreatePullRequest struct {
			PullRequest *gqlPull `json:"pullRequest"`
		} `json:"createPullRequest"`
	}
	if err := p.mutate(ctx, "PullRequestCreate", "CreatePullRequestInput", "createPullRequest", "pullRequest { "+pullTargetFields+" }", input, &data); err != nil {
		if strings.Contains(err.Error(), "A pull request already exists for") {
			return nil, &multiError{err, scm.ErrAlreadyExists}
		}
		return nil, err
	}
	if data.CreatePullRequest.PullRequest == nil {
		return nil, errors.New("GitHub did not return the created pull request")
	}
	created := data.CreatePullRequest.PullRequest.target()
	if len(ids[0]) > 0 || milestone != "" {
		update := map[string]any{"pullRequestId": created.ID}
		if len(ids[0]) > 0 {
			update["labelIds"] = ids[0]
		}
		if milestone != "" {
			update["milestoneId"] = milestone
		}
		if err := p.mutate(ctx, "PullRequestCreateMetadata", "UpdatePullRequestInput", "updatePullRequest", "pullRequest { id }", update, nil); err != nil {
			return created, err
		}
		created.Labels = slices.Clone(in.Labels)
		created.Milestone = in.Milestone
	}
	if len(in.Assignees) > 0 {
		if err := p.replaceAssignees(ctx, created.ID, in.Assignees); err != nil {
			return created, err
		}
		created.Assignees = slices.Clone(in.Assignees)
	}
	if err := p.requestReviews(ctx, created.ID, in.Reviewers, true); err != nil {
		return created, err
	}
	created.ReviewRequests = slices.Clone(in.Reviewers)
	return created, nil
}

// mergeLogins returns current plus add minus remove, compared without case,
// and whether that differs from current.
func mergeLogins(current, add, remove []string) ([]string, bool) {
	out := slices.Clone(current)
	has := func(list []string, s string) bool {
		return slices.ContainsFunc(list, func(v string) bool { return strings.EqualFold(v, s) })
	}
	for _, a := range add {
		if !has(out, a) {
			out = append(out, a)
		}
	}
	out = slices.DeleteFunc(out, func(v string) bool { return has(remove, v) })
	changed := len(out) != len(current)
	for _, v := range out {
		if !has(current, v) {
			changed = true
		}
	}
	return out, changed
}

// EditPullRequest implements scm.PullRequestWriter. Labels and the
// milestone are resolved before anything changes.
func (p *Provider) EditPullRequest(ctx context.Context, repo string, pr scm.PullRequestRef, in scm.PullRequestEdit) error {
	ids, err := p.labelIDs(ctx, repo, in.AddLabels, in.RemoveLabels)
	if err != nil {
		return err
	}
	var milestone *string
	if in.Milestone != nil {
		id := ""
		if *in.Milestone != "" {
			if id, err = p.milestoneID(ctx, repo, *in.Milestone); err != nil {
				return err
			}
		}
		milestone = &id
	}
	var current *scm.PullRequestTarget
	if len(in.AddAssignees)+len(in.RemoveAssignees)+len(in.AddReviewers)+len(in.RemoveReviewers) > 0 || pr.ID == "" {
		if current, err = p.PullRequestTarget(ctx, repo, pr.Number); err != nil {
			return err
		}
		pr.ID = current.ID
	}
	update := map[string]any{"pullRequestId": pr.ID}
	for key, value := range map[string]*string{"title": in.Title, "body": in.Body, "baseRefName": in.Base} {
		if value != nil {
			update[key] = *value
		}
	}
	if milestone != nil {
		if *milestone == "" {
			update["milestoneId"] = nil
		} else {
			update["milestoneId"] = *milestone
		}
	}
	if len(update) > 1 {
		if err := p.mutate(ctx, "PullRequestUpdate", "UpdatePullRequestInput", "updatePullRequest", "pullRequest { id }", update, nil); err != nil {
			return err
		}
	}
	if len(ids[0]) > 0 {
		input := map[string]any{"labelableId": pr.ID, "labelIds": ids[0]}
		if err := p.mutate(ctx, "PullRequestLabelsAdd", "AddLabelsToLabelableInput", "addLabelsToLabelable", "clientMutationId", input, nil); err != nil {
			return err
		}
	}
	if len(ids[1]) > 0 {
		input := map[string]any{"labelableId": pr.ID, "labelIds": ids[1]}
		if err := p.mutate(ctx, "PullRequestLabelsRemove", "RemoveLabelsFromLabelableInput", "removeLabelsFromLabelable", "clientMutationId", input, nil); err != nil {
			return err
		}
	}
	if current != nil {
		if assignees, changed := mergeLogins(current.Assignees, in.AddAssignees, in.RemoveAssignees); changed {
			if err := p.replaceAssignees(ctx, pr.ID, assignees); err != nil {
				return err
			}
		}
		if reviewers, changed := mergeLogins(current.ReviewRequests, in.AddReviewers, in.RemoveReviewers); changed || len(in.AddReviewers) > 0 {
			if err := p.requestReviews(ctx, pr.ID, reviewers, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// SetPullRequestDraft implements scm.PullRequestWriter.
func (p *Provider) SetPullRequestDraft(ctx context.Context, repo string, pr scm.PullRequestRef, draft bool) error {
	id, err := p.pullID(ctx, repo, pr)
	if err != nil {
		return err
	}
	input := map[string]any{"pullRequestId": id}
	if draft {
		return p.mutate(ctx, "ConvertPullRequestToDraft", "ConvertPullRequestToDraftInput", "convertPullRequestToDraft", "pullRequest { id }", input, nil)
	}
	return p.mutate(ctx, "PullRequestReadyForReview", "MarkPullRequestReadyForReviewInput", "markPullRequestReadyForReview", "pullRequest { id }", input, nil)
}

// ListPullRequestReviews implements scm.PullRequestWriter.
func (p *Provider) ListPullRequestReviews(ctx context.Context, repo string, pr scm.PullRequestRef) ([]scm.ReviewRecord, error) {
	variables, err := repoVariables(repo)
	if err != nil {
		return nil, err
	}
	variables["number"], variables["first"] = pr.Number, 100
	query := `query PullRequestWriteReviews($owner: String!, $repo: String!, $number: Int!, $first: Int!, $after: String) {
	repository(owner: $owner, name: $repo) { pullRequest(number: $number) { reviews(first: $first, after: $after) { nodes { ` + reviewFields + ` } pageInfo { hasNextPage endCursor } } } }
}`
	var reviews []scm.ReviewRecord
	for range maxConnectionPages {
		var data struct {
			Repository struct {
				PullRequest *struct {
					Reviews struct {
						Nodes    []gqlReview `json:"nodes"`
						PageInfo pageInfo    `json:"pageInfo"`
					} `json:"reviews"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}
		if err := p.graphQL(ctx, query, variables, &data); err != nil {
			return nil, err
		}
		if data.Repository.PullRequest == nil {
			return nil, fmt.Errorf("pull request #%d not found: %w", pr.Number, fs.ErrNotExist)
		}
		page := data.Repository.PullRequest.Reviews
		for _, r := range page.Nodes {
			reviews = append(reviews, r.record())
		}
		if !page.PageInfo.HasNextPage || page.PageInfo.EndCursor == "" {
			return reviews, nil
		}
		variables["after"] = page.PageInfo.EndCursor
	}
	return reviews, nil
}

// CreatePullRequestReview implements scm.PullRequestWriter.
func (p *Provider) CreatePullRequestReview(ctx context.Context, repo string, pr scm.PullRequestRef, in scm.ReviewCreate) (*scm.ReviewRecord, error) {
	id, err := p.pullID(ctx, repo, pr)
	if err != nil {
		return nil, err
	}
	input := map[string]any{"pullRequestId": id, "event": in.Event, "body": in.Body}
	if in.CommitOID != "" {
		input["commitOID"] = in.CommitOID
	}
	var data struct {
		AddPullRequestReview struct {
			PullRequestReview *gqlReview `json:"pullRequestReview"`
		} `json:"addPullRequestReview"`
	}
	if err := p.mutate(ctx, "PullRequestReviewAdd", "AddPullRequestReviewInput", "addPullRequestReview", "pullRequestReview { "+reviewFields+" }", input, &data); err != nil {
		return nil, err
	}
	if data.AddPullRequestReview.PullRequestReview == nil {
		return nil, errors.New("GitHub did not return the review")
	}
	record := data.AddPullRequestReview.PullRequestReview.record()
	return &record, nil
}

// MergePullRequest implements scm.PullRequestWriter.
func (p *Provider) MergePullRequest(ctx context.Context, repo string, pr scm.PullRequestRef, in scm.PullRequestMerge) (*scm.MergeResult, error) {
	id, err := p.pullID(ctx, repo, pr)
	if err != nil {
		return nil, err
	}
	method := strings.ToUpper(in.Method)
	if method != "MERGE" && method != "SQUASH" && method != "REBASE" {
		return nil, fmt.Errorf("unknown merge method %q", in.Method)
	}
	input := map[string]any{"pullRequestId": id, "mergeMethod": method}
	if in.Subject != "" {
		input["commitHeadline"] = in.Subject
	}
	if in.Body != "" || in.BodySet {
		input["commitBody"] = in.Body
	}
	if in.ExpectedHeadOID != "" {
		input["expectedHeadOid"] = in.ExpectedHeadOID
	}
	var data struct {
		MergePullRequest struct {
			PullRequest *struct {
				State       string `json:"state"`
				MergeCommit *struct {
					OID string `json:"oid"`
				} `json:"mergeCommit"`
			} `json:"pullRequest"`
		} `json:"mergePullRequest"`
	}
	if err := p.mutate(ctx, "PullRequestMerge", "MergePullRequestInput", "mergePullRequest", "pullRequest { id state mergeCommit { oid } }", input, &data); err != nil {
		return nil, err
	}
	result := &scm.MergeResult{}
	if merged := data.MergePullRequest.PullRequest; merged != nil {
		result.Merged = merged.State == "MERGED"
		if merged.MergeCommit != nil {
			result.SHA = merged.MergeCommit.OID
		}
	}
	return result, nil
}

// SetPullRequestState implements scm.PullRequestWriter.
func (p *Provider) SetPullRequestState(ctx context.Context, repo string, pr scm.PullRequestRef, state string) error {
	id, err := p.pullID(ctx, repo, pr)
	if err != nil {
		return err
	}
	input := map[string]any{"pullRequestId": id}
	switch state {
	case "CLOSED":
		return p.mutate(ctx, "PullRequestClose", "ClosePullRequestInput", "closePullRequest", "pullRequest { id }", input, nil)
	case "OPEN":
		return p.mutate(ctx, "PullRequestReopen", "ReopenPullRequestInput", "reopenPullRequest", "pullRequest { id }", input, nil)
	}
	return fmt.Errorf("unknown pull request state %q", state)
}

// DeleteBranch implements scm.PullRequestWriter. GitHub reports a missing
// branch with 422 "Reference does not exist"; that error also matches
// fs.ErrNotExist.
func (p *Provider) DeleteBranch(ctx context.Context, repo, branch string) error {
	endpoint, err := repoPath(repo)
	if err != nil {
		return err
	}
	if branch == "" || strings.HasPrefix(branch, "-") {
		return fmt.Errorf("invalid branch name %q", branch)
	}
	_, err = p.api(ctx, http.MethodDelete, endpoint+"/git/refs/"+url.PathEscape("heads/"+branch), nil, nil, nil)
	if httpErr, ok := errors.AsType[*scm.HTTPError](err); ok && httpErr.StatusCode == http.StatusUnprocessableEntity &&
		strings.Contains(httpErr.Message, "Reference does not exist") {
		return &multiError{err, fs.ErrNotExist}
	}
	return err
}
