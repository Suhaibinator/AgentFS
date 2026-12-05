package github

// Owner: group G1 (pr-read). The GraphQL selections and queries port GitHub
// CLI v2.106.1 (MIT License, Copyright (c) 2019 GitHub Inc.,
// github.com/cli/cli api/query_builder.go, pkg/cmd/pr/shared/finder.go,
// lister.go, pkg/cmd/pr/list/http.go, pkg/cmd/pr/status/http.go and
// pkg/cmd/pr/checks/checks.go), so the provider fetches the same data gh
// does and decodes the same response shapes.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
)

// nestedPageLimit bounds the extra pages fetched for a pull request's
// comments, reviews and checks (100 items each), so a pathological pull
// request cannot exhaust memory.
const nestedPageLimit = 50

// pullRequestSelections maps gh --json fields to GraphQL selections, as
// gh's api.IssueGraphQL does. Fields not listed are scalar fields selected
// by name. projectCards (classic projects, retired on github.com) is never
// requested and exports as an empty list.
var pullRequestSelections = map[string]string{
	"author":                     `author{login,...on User{id,name}}`,
	"mergedBy":                   `mergedBy{login,...on User{id,name}}`,
	"headRepositoryOwner":        `headRepositoryOwner{id,login,...on User{name}}`,
	"headRepository":             `headRepository{id,name,nameWithOwner}`,
	"assignees":                  `assignees(first:100){nodes{id,login,name,databaseId},totalCount}`,
	"labels":                     `labels(first:100){nodes{id,name,description,color},totalCount}`,
	"projectItems":               `projectItems(first:100){nodes{id,project{id,title},status:fieldValueByName(name:"Status"){...on ProjectV2ItemFieldSingleSelectValue{optionId,name}}},totalCount}`,
	"projectCards":               ``,
	"milestone":                  `milestone{number,title,description,dueOn}`,
	"reactionGroups":             `reactionGroups{content,users{totalCount}}`,
	"mergeCommit":                `mergeCommit{oid}`,
	"potentialMergeCommit":       `potentialMergeCommit{oid}`,
	"autoMergeRequest":           `autoMergeRequest{authorEmail,commitBody,commitHeadline,mergeMethod,enabledAt,enabledBy{login,...on User{id,name}}}`,
	"comments":                   `comments(first:100){nodes{id,author{login,...on User{id,name}},authorAssociation,body,createdAt,includesCreatedEdit,isMinimized,minimizedReason,reactionGroups{content,users{totalCount}},url,viewerDidAuthor},pageInfo{hasNextPage,endCursor},totalCount}`,
	"reviewRequests":             `reviewRequests(first:100){nodes{requestedReviewer{__typename,...on User{login,name},...on Bot{login},...on Team{organization{login}name,slug}}}}`,
	"reviews":                    `reviews(first:100){nodes{id,author{login},authorAssociation,submittedAt,body,state,commit{oid},reactionGroups{content,users{totalCount}}}pageInfo{hasNextPage,endCursor}totalCount}`,
	"latestReviews":              `latestReviews(first:100){nodes{author{login},authorAssociation,submittedAt,body,state}}`,
	"files":                      `files(first:100){nodes{additions,deletions,path,changeType}}`,
	"commits":                    `commits(first:100){nodes{commit{authors(first:100){nodes{name,email,user{id,login}}},messageHeadline,messageBody,oid,committedDate,authoredDate}}}`,
	"requiresStrictStatusChecks": `baseRef{branchProtectionRule{requiresStrictStatusChecks}}`,
	"statusCheckRollup":          statusCheckRollupSelection,
	"closingIssuesReferences":    `closingIssuesReferences(first:100){nodes{id,number,url,repository{id,name,owner{id,login}}}pageInfo{hasNextPage,endCursor}}`,
}

const checkContextSelection = `nodes{__typename,...on StatusContext{context,state,targetUrl,createdAt,description},...on CheckRun{name,checkSuite{workflowRun{event,workflow{name}}},status,conclusion,startedAt,completedAt,detailsUrl}},pageInfo{hasNextPage,endCursor}`

const statusCheckRollupSelection = `statusCheckRollup:commits(last:1){nodes{commit{statusCheckRollup{contexts(first:100){` + checkContextSelection + `}}}}}`

// pullRequestScalars are the gh --json fields selected by name.
var pullRequestScalars = []string{
	"id", "fullDatabaseId", "number", "title", "body", "state", "closed", "url", "isDraft",
	"baseRefName", "baseRefOid", "headRefName", "headRefOid", "isCrossRepository",
	"maintainerCanModify", "mergeable", "mergeStateStatus", "reviewDecision", "additions",
	"deletions", "changedFiles", "createdAt", "updatedAt", "closedAt", "mergedAt",
}

// pullRequestFragment returns "fragment NAME on PullRequest{...}" for
// fields, rejecting names that are not gh pull request fields so nothing
// but known selections reaches the query.
func pullRequestFragment(name string, fields []string) (string, error) {
	selected := make([]string, 0, len(fields))
	seen := map[string]bool{}
	for _, field := range fields {
		if seen[field] {
			continue
		}
		seen[field] = true
		if selection, ok := pullRequestSelections[field]; ok {
			if selection != "" {
				selected = append(selected, selection)
			}
			continue
		}
		if !slices.Contains(pullRequestScalars, field) {
			return "", fmt.Errorf("unknown pull request field %q", field)
		}
		selected = append(selected, field)
	}
	if len(selected) == 0 {
		selected = append(selected, "number")
	}
	return "fragment " + name + " on PullRequest{" + strings.Join(selected, ",") + "}", nil
}

func withFields(fields []string, extra ...string) []string {
	out := slices.Clone(fields)
	for _, f := range extra {
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

type pageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

type gqlAuthor struct {
	ID    string `json:"id"`
	Login string `json:"login"`
	Name  string `json:"name"`
}

func (a gqlAuthor) actor() scm.Actor { return scm.Actor{ID: a.ID, Login: a.Login, Name: a.Name} }

type gqlPullComments struct {
	Nodes []struct {
		ID                  string              `json:"id"`
		Author              gqlAuthor           `json:"author"`
		AuthorAssociation   string              `json:"authorAssociation"`
		Body                string              `json:"body"`
		CreatedAt           time.Time           `json:"createdAt"`
		IncludesCreatedEdit bool                `json:"includesCreatedEdit"`
		IsMinimized         bool                `json:"isMinimized"`
		MinimizedReason     string              `json:"minimizedReason"`
		ReactionGroups      []scm.ReactionGroup `json:"reactionGroups"`
		URL                 string              `json:"url"`
		ViewerDidAuthor     bool                `json:"viewerDidAuthor"`
	} `json:"nodes"`
	PageInfo   pageInfo `json:"pageInfo"`
	TotalCount int      `json:"totalCount"`
}

type gqlReviews struct {
	Nodes []struct {
		ID                  string              `json:"id"`
		Author              gqlAuthor           `json:"author"`
		AuthorAssociation   string              `json:"authorAssociation"`
		Body                string              `json:"body"`
		SubmittedAt         *time.Time          `json:"submittedAt"`
		IncludesCreatedEdit bool                `json:"includesCreatedEdit"`
		ReactionGroups      []scm.ReactionGroup `json:"reactionGroups"`
		State               string              `json:"state"`
		URL                 string              `json:"url"`
		Commit              scm.CommitRef       `json:"commit"`
	} `json:"nodes"`
	PageInfo   pageInfo `json:"pageInfo"`
	TotalCount int      `json:"totalCount"`
}

type gqlCheckContext struct {
	TypeName   string `json:"__typename"`
	Name       string `json:"name"`
	Context    string `json:"context"`
	IsRequired bool   `json:"isRequired"`
	CheckSuite struct {
		WorkflowRun struct {
			Event    string `json:"event"`
			Workflow struct {
				Name string `json:"name"`
			} `json:"workflow"`
		} `json:"workflowRun"`
	} `json:"checkSuite"`
	Status      string     `json:"status"`
	Conclusion  string     `json:"conclusion"`
	StartedAt   *time.Time `json:"startedAt"`
	CompletedAt *time.Time `json:"completedAt"`
	DetailsURL  string     `json:"detailsUrl"`
	Description string     `json:"description"`
	State       string     `json:"state"`
	TargetURL   string     `json:"targetUrl"`
	CreatedAt   *time.Time `json:"createdAt"`
}

func (c gqlCheckContext) check() scm.Check {
	out := scm.Check{
		Kind: c.TypeName, Name: c.Name, Workflow: c.CheckSuite.WorkflowRun.Workflow.Name, Status: c.Status,
		Conclusion: c.Conclusion, State: c.State, Description: c.Description, Event: c.CheckSuite.WorkflowRun.Event,
		Link: c.DetailsURL, StartedAt: c.StartedAt, CompletedAt: c.CompletedAt, CreatedAt: c.CreatedAt,
		IsRequired: c.IsRequired,
	}
	if out.Name == "" {
		out.Name = c.Context
	}
	if out.Link == "" {
		out.Link = c.TargetURL
	}
	return out
}

type gqlContexts struct {
	Nodes    []gqlCheckContext `json:"nodes"`
	PageInfo pageInfo          `json:"pageInfo"`
}

type gqlRollup struct {
	Nodes []struct {
		Commit struct {
			StatusCheckRollup *struct {
				Contexts gqlContexts `json:"contexts"`
			} `json:"statusCheckRollup"`
		} `json:"commit"`
	} `json:"nodes"`
}

// contexts returns the head commit's checks and whether a commit exists.
func (r gqlRollup) contexts() (contexts gqlContexts, hasCommit bool) {
	if len(r.Nodes) == 0 {
		return gqlContexts{}, false
	}
	if rollup := r.Nodes[0].Commit.StatusCheckRollup; rollup != nil {
		return rollup.Contexts, true
	}
	return gqlContexts{}, true
}

type gqlUser struct {
	ID         string `json:"id"`
	Login      string `json:"login"`
	Name       string `json:"name"`
	DatabaseID int64  `json:"databaseId"`
}

type gqlAutoMerge struct {
	AuthorEmail    *string   `json:"authorEmail"`
	CommitBody     *string   `json:"commitBody"`
	CommitHeadline *string   `json:"commitHeadline"`
	MergeMethod    string    `json:"mergeMethod"`
	EnabledAt      time.Time `json:"enabledAt"`
	EnabledBy      gqlAuthor `json:"enabledBy"`
}

type gqlCommit struct {
	Commit struct {
		OID     string `json:"oid"`
		Authors struct {
			Nodes []struct {
				Name  string `json:"name"`
				Email string `json:"email"`
				User  struct {
					ID    string `json:"id"`
					Login string `json:"login"`
				} `json:"user"`
			} `json:"nodes"`
		} `json:"authors"`
		MessageHeadline string    `json:"messageHeadline"`
		MessageBody     string    `json:"messageBody"`
		CommittedDate   time.Time `json:"committedDate"`
		AuthoredDate    time.Time `json:"authoredDate"`
	} `json:"commit"`
}

type gqlProjectItem struct {
	ID      string `json:"id"`
	Project struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	} `json:"project"`
	Status struct {
		OptionID string `json:"optionId"`
		Name     string `json:"name"`
	} `json:"status"`
}

type gqlRequestedReviewer struct {
	TypeName     string `json:"__typename"`
	Login        string `json:"login"`
	Name         string `json:"name"`
	Slug         string `json:"slug"`
	Organization struct {
		Login string `json:"login"`
	} `json:"organization"`
}

// gqlPullRequest decodes the pull request selections above. Decoding is
// case-insensitive, as gh's is.
type gqlPullRequest struct {
	ID                   string         `json:"id"`
	FullDatabaseID       string         `json:"fullDatabaseId"`
	Number               int            `json:"number"`
	Title                string         `json:"title"`
	State                string         `json:"state"`
	Closed               bool           `json:"closed"`
	URL                  string         `json:"url"`
	BaseRefName          string         `json:"baseRefName"`
	BaseRefOid           string         `json:"baseRefOid"`
	HeadRefName          string         `json:"headRefName"`
	HeadRefOid           string         `json:"headRefOid"`
	Body                 string         `json:"body"`
	Mergeable            string         `json:"mergeable"`
	Additions            int            `json:"additions"`
	Deletions            int            `json:"deletions"`
	ChangedFiles         int            `json:"changedFiles"`
	MergeStateStatus     string         `json:"mergeStateStatus"`
	CreatedAt            time.Time      `json:"createdAt"`
	UpdatedAt            time.Time      `json:"updatedAt"`
	ClosedAt             *time.Time     `json:"closedAt"`
	MergedAt             *time.Time     `json:"mergedAt"`
	IsCrossRepository    bool           `json:"isCrossRepository"`
	IsDraft              bool           `json:"isDraft"`
	MaintainerCanModify  bool           `json:"maintainerCanModify"`
	ReviewDecision       string         `json:"reviewDecision"`
	AutoMergeRequest     *gqlAutoMerge  `json:"autoMergeRequest"`
	MergeCommit          *scm.CommitRef `json:"mergeCommit"`
	PotentialMergeCommit *scm.CommitRef `json:"potentialMergeCommit"`
	Files                struct {
		Nodes []scm.PullRequestFile `json:"nodes"`
	} `json:"files"`
	Author              gqlAuthor    `json:"author"`
	MergedBy            *gqlAuthor   `json:"mergedBy"`
	HeadRepositoryOwner gqlAuthor    `json:"headRepositoryOwner"`
	HeadRepository      *scm.RepoRef `json:"headRepository"`
	BaseRef             struct {
		BranchProtectionRule struct {
			RequiresStrictStatusChecks   bool `json:"requiresStrictStatusChecks"`
			RequiredApprovingReviewCount int  `json:"requiredApprovingReviewCount"`
		} `json:"branchProtectionRule"`
	} `json:"baseRef"`
	Commits struct {
		TotalCount int         `json:"totalCount"`
		Nodes      []gqlCommit `json:"nodes"`
	} `json:"commits"`
	StatusCheckRollup gqlRollup `json:"statusCheckRollup"`
	Assignees         struct {
		Nodes      []gqlUser `json:"nodes"`
		TotalCount int       `json:"totalCount"`
	} `json:"assignees"`
	Labels struct {
		Nodes      []scm.Label `json:"nodes"`
		TotalCount int         `json:"totalCount"`
	} `json:"labels"`
	ProjectItems struct {
		Nodes      []gqlProjectItem `json:"nodes"`
		TotalCount int              `json:"totalCount"`
	} `json:"projectItems"`
	// ProjectCards (classic projects) are never selected; they decode for
	// recorded responses that include them.
	ProjectCards struct {
		Nodes      []*scm.ProjectCard `json:"nodes"`
		TotalCount int                `json:"totalCount"`
	} `json:"projectCards"`
	Milestone      *scm.Milestone      `json:"milestone"`
	Comments       gqlPullComments     `json:"comments"`
	ReactionGroups []scm.ReactionGroup `json:"reactionGroups"`
	Reviews        gqlReviews          `json:"reviews"`
	LatestReviews  gqlReviews          `json:"latestReviews"`
	ReviewRequests struct {
		Nodes []struct {
			RequestedReviewer gqlRequestedReviewer `json:"requestedReviewer"`
		} `json:"nodes"`
	} `json:"reviewRequests"`
	ClosingIssuesReferences struct {
		Nodes []scm.IssueReference `json:"nodes"`
	} `json:"closingIssuesReferences"`
	// SearchRepository is selected by search queries so results outside the
	// authorized repository can be dropped.
	SearchRepository *struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"searchRepository"`
}

func (g *gqlPullRequest) pullRequest() scm.PullRequest {
	pr := scm.PullRequest{
		ID: g.ID, FullDatabaseID: g.FullDatabaseID, Number: g.Number, Title: g.Title, Body: g.Body,
		State: g.State, Closed: g.Closed, URL: g.URL, IsDraft: g.IsDraft, Author: g.Author.actor(),
		BaseRefName: g.BaseRefName, BaseRefOid: g.BaseRefOid, HeadRefName: g.HeadRefName, HeadRefOid: g.HeadRefOid,
		HeadRepository: g.HeadRepository, HeadRepositoryOwner: g.HeadRepositoryOwner.actor(),
		IsCrossRepository: g.IsCrossRepository, MaintainerCanModify: g.MaintainerCanModify, Mergeable: g.Mergeable,
		MergeStateStatus: g.MergeStateStatus, ReviewDecision: g.ReviewDecision, Additions: g.Additions,
		Deletions: g.Deletions, ChangedFiles: g.ChangedFiles, CreatedAt: g.CreatedAt, UpdatedAt: g.UpdatedAt,
		ClosedAt: g.ClosedAt, MergedAt: g.MergedAt, MergeCommit: g.MergeCommit, PotentialMergeCommit: g.PotentialMergeCommit,
		Labels: g.Labels.Nodes, Milestone: g.Milestone, Files: g.Files.Nodes, ReactionGroups: g.ReactionGroups,
		ClosingIssuesReferences:      g.ClosingIssuesReferences.Nodes,
		CommitsCount:                 g.Commits.TotalCount,
		AssigneesCount:               g.Assignees.TotalCount,
		LabelsCount:                  g.Labels.TotalCount,
		ProjectItemsCount:            g.ProjectItems.TotalCount,
		ProjectCardsCount:            g.ProjectCards.TotalCount,
		RequiresStrictStatusChecks:   g.BaseRef.BranchProtectionRule.RequiresStrictStatusChecks,
		RequiredApprovingReviewCount: g.BaseRef.BranchProtectionRule.RequiredApprovingReviewCount,
	}
	if g.MergedBy != nil {
		mergedBy := g.MergedBy.actor()
		pr.MergedBy = &mergedBy
	}
	if a := g.AutoMergeRequest; a != nil {
		pr.AutoMergeRequest = &scm.AutoMergeRequest{AuthorEmail: a.AuthorEmail, CommitBody: a.CommitBody,
			CommitHeadline: a.CommitHeadline, MergeMethod: a.MergeMethod, EnabledAt: a.EnabledAt, EnabledBy: a.EnabledBy.actor()}
	}
	for _, a := range g.Assignees.Nodes {
		pr.Assignees = append(pr.Assignees, scm.Actor{ID: a.ID, Login: a.Login, Name: a.Name, DatabaseID: a.DatabaseID})
	}
	for _, card := range g.ProjectCards.Nodes {
		if card != nil {
			pr.ProjectCards = append(pr.ProjectCards, *card)
		}
	}
	for _, item := range g.ProjectItems.Nodes {
		pr.ProjectItems = append(pr.ProjectItems, scm.ProjectItem{ID: item.ID, ProjectID: item.Project.ID,
			ProjectTitle: item.Project.Title, StatusID: item.Status.OptionID, StatusName: item.Status.Name})
	}
	for _, r := range g.ReviewRequests.Nodes {
		reviewer := r.RequestedReviewer
		actor := scm.Actor{Login: reviewer.Login, Name: reviewer.Name, Type: reviewer.TypeName, IsBot: reviewer.TypeName == "Bot"}
		if reviewer.TypeName == "Team" {
			actor.Login = reviewer.Organization.Login + "/" + reviewer.Slug
		}
		pr.ReviewRequests = append(pr.ReviewRequests, actor)
	}
	for _, n := range g.Commits.Nodes {
		c := n.Commit
		commit := scm.PRCommit{OID: c.OID, MessageHeadline: c.MessageHeadline, MessageBody: c.MessageBody,
			CommittedDate: c.CommittedDate, AuthoredDate: c.AuthoredDate, Authors: []scm.CommitAuthor{}}
		for _, a := range c.Authors.Nodes {
			commit.Authors = append(commit.Authors, scm.CommitAuthor{Name: a.Name, Email: a.Email, ID: a.User.ID, Login: a.User.Login})
		}
		pr.Commits = append(pr.Commits, commit)
	}
	appendComments(&pr, g.Comments)
	pr.Reviews = appendReviews(nil, g.Reviews)
	pr.LatestReviews = appendReviews(nil, g.LatestReviews)
	contexts, hasCommit := g.StatusCheckRollup.contexts()
	if hasCommit {
		// A head commit without checks exports as [] rather than null.
		pr.StatusCheckRollup = make([]scm.Check, 0, len(contexts.Nodes))
	}
	for _, c := range contexts.Nodes {
		pr.StatusCheckRollup = append(pr.StatusCheckRollup, c.check())
	}
	return pr
}

func appendReviews(reviews []scm.Review, page gqlReviews) []scm.Review {
	for _, r := range page.Nodes {
		reviews = append(reviews, scm.Review{
			ID: r.ID, Author: r.Author.actor(), AuthorAssociation: r.AuthorAssociation, Body: r.Body,
			SubmittedAt: r.SubmittedAt, IncludesCreatedEdit: r.IncludesCreatedEdit, ReactionGroups: r.ReactionGroups,
			State: r.State, URL: r.URL, CommitOID: r.Commit.OID,
		})
	}
	return reviews
}

func appendComments(pr *scm.PullRequest, page gqlPullComments) {
	for _, c := range page.Nodes {
		pr.Comments = append(pr.Comments, scm.Comment{
			ID: c.ID, Author: c.Author.actor(), AuthorAssociation: c.AuthorAssociation, Body: c.Body,
			CreatedAt: c.CreatedAt, IncludesCreatedEdit: c.IncludesCreatedEdit, IsMinimized: c.IsMinimized,
			MinimizedReason: c.MinimizedReason, URL: c.URL, ViewerDidAuthor: c.ViewerDidAuthor,
		})
		if c.ReactionGroups != nil {
			if pr.CommentReactions == nil {
				pr.CommentReactions = map[string][]scm.ReactionGroup{}
			}
			pr.CommentReactions[c.ID] = c.ReactionGroups
		}
	}
}

// notFoundError is a lookup that found nothing; it matches fs.ErrNotExist
// and prints gh's message.
type notFoundError struct{ message string }

func (e *notFoundError) Error() string { return e.message }
func (e *notFoundError) Unwrap() error { return fs.ErrNotExist }

func validNumber(number int) error {
	if number <= 0 {
		return errors.New("pull request number must be positive")
	}
	return nil
}

// listPullRequests lists pull requests for ListPullRequests. Filters that only the
// search API supports (author, assignee, labels, draft and free text) use
// it, as gh does; the provider builds the query and scopes it to repo.
func (p *Provider) listPullRequests(ctx context.Context, repo string, opts scm.PullRequestListOptions) (*scm.PullRequestList, error) {
	owner, name, err := splitRepo(repo)
	if err != nil {
		return nil, err
	}
	if opts.Limit <= 0 {
		return nil, errors.New("limit must be positive")
	}
	fields := opts.Fields
	if len(fields) == 0 {
		fields = []string{"number", "title", "state", "url", "headRefName", "headRepositoryOwner", "isCrossRepository", "isDraft", "createdAt"}
	}
	fragment, err := pullRequestFragment("pr", fields)
	if err != nil {
		return nil, err
	}
	if opts.Draft != nil || opts.Author != "" || opts.Assignee != "" || opts.Search != "" || len(opts.Labels) > 0 {
		return p.searchPullRequests(ctx, owner, name, fragment, opts)
	}
	query := `query PullRequestList($owner: String!, $repo: String!, $limit: Int!, $endCursor: String, $baseBranch: String, $headBranch: String, $state: [PullRequestState!] = OPEN) {
	repository(owner: $owner, name: $repo) {
		pullRequests(states: $state, baseRefName: $baseBranch, headRefName: $headBranch, first: $limit, after: $endCursor, orderBy: {field: CREATED_AT, direction: DESC}) {
			totalCount
			nodes { ...pr }
			pageInfo { hasNextPage endCursor }
		}
	}
}` + "\n" + fragment
	variables := map[string]any{"owner": owner, "repo": name}
	switch opts.State {
	case "open", "":
		variables["state"] = []string{"OPEN"}
	case "closed":
		variables["state"] = []string{"CLOSED", "MERGED"}
	case "merged":
		variables["state"] = []string{"MERGED"}
	case "all":
		variables["state"] = []string{"OPEN", "CLOSED", "MERGED"}
	default:
		return nil, fmt.Errorf("invalid state: %s", opts.State)
	}
	if opts.Base != "" {
		variables["baseBranch"] = opts.Base
	}
	if opts.Head != "" {
		variables["headBranch"] = opts.Head
	}
	result := &scm.PullRequestList{}
	seen := map[int]bool{}
	pageLimit := min(opts.Limit, 100)
	for {
		variables["limit"] = pageLimit
		var data struct {
			Repository struct {
				PullRequests struct {
					TotalCount int              `json:"totalCount"`
					Nodes      []gqlPullRequest `json:"nodes"`
					PageInfo   pageInfo         `json:"pageInfo"`
				} `json:"pullRequests"`
			} `json:"repository"`
		}
		if err := p.graphQL(ctx, query, variables, &data); err != nil {
			return nil, err
		}
		page := data.Repository.PullRequests
		result.TotalCount = page.TotalCount
		for i := range page.Nodes {
			node := &page.Nodes[i]
			if seen[node.Number] && node.Number > 0 {
				continue
			}
			seen[node.Number] = true
			result.PullRequests = append(result.PullRequests, node.pullRequest())
			if len(result.PullRequests) == opts.Limit {
				return result, nil
			}
		}
		if !page.PageInfo.HasNextPage || page.PageInfo.EndCursor == "" {
			return result, nil
		}
		variables["endCursor"] = page.PageInfo.EndCursor
		pageLimit = min(pageLimit, opts.Limit-len(result.PullRequests))
	}
}

func (p *Provider) searchPullRequests(ctx context.Context, owner, name, fragment string, opts scm.PullRequestListOptions) (*scm.PullRequestList, error) {
	q, err := pullRequestSearchQuery(owner+"/"+name, opts)
	if err != nil {
		return nil, err
	}
	// The selection adds the result's repository so that nothing outside
	// the authorized repository is returned, whatever the query matched.
	fragment = strings.TrimSuffix(fragment, "}") + ",searchRepository:repository{nameWithOwner}}"
	query := `query PullRequestSearch($q: String!, $type: SearchType!, $limit: Int!, $endCursor: String) {
	search(query: $q, type: $type, first: $limit, after: $endCursor) {
		issueCount
		nodes { ...pr }
		pageInfo { hasNextPage endCursor }
	}
}` + "\n" + fragment
	variables := map[string]any{"q": q, "type": "ISSUE"}
	result := &scm.PullRequestList{SearchCapped: opts.Limit > 1000}
	seen := map[int]bool{}
	pageLimit := min(opts.Limit, 100)
	for {
		variables["limit"] = pageLimit
		var data struct {
			Search struct {
				IssueCount int              `json:"issueCount"`
				Nodes      []gqlPullRequest `json:"nodes"`
				PageInfo   pageInfo         `json:"pageInfo"`
			} `json:"search"`
		}
		if err := p.graphQL(ctx, query, variables, &data); err != nil {
			return nil, err
		}
		page := data.Search
		result.TotalCount = page.IssueCount
		for i := range page.Nodes {
			node := &page.Nodes[i]
			if node.SearchRepository == nil || !strings.EqualFold(node.SearchRepository.NameWithOwner, owner+"/"+name) {
				continue
			}
			if seen[node.Number] && node.Number > 0 {
				continue
			}
			seen[node.Number] = true
			result.PullRequests = append(result.PullRequests, node.pullRequest())
			if len(result.PullRequests) == opts.Limit {
				return result, nil
			}
		}
		if !page.PageInfo.HasNextPage || page.PageInfo.EndCursor == "" {
			return result, nil
		}
		variables["endCursor"] = page.PageInfo.EndCursor
		pageLimit = min(pageLimit, opts.Limit-len(result.PullRequests))
	}
}

// pullSearchQuote quotes a qualifier value as gh's search.Query does.
func pullSearchQuote(s string) string {
	if strings.ContainsAny(s, " \"\t\r\n") {
		return strconv.Quote(s)
	}
	return s
}

// pullRequestSearchQuery builds gh's standard search string: the free text
// followed by the qualifiers sorted by name, always scoped with
// repo:OWNER/NAME. Qualifier values must not contain quotes, backslashes or
// control characters, so they cannot end their quoting. Free text that uses
// boolean operators or parentheses must balance and is grouped, so it
// cannot widen the repository scope that follows it.
func pullRequestSearchQuery(repo string, opts scm.PullRequestListOptions) (string, error) {
	type qualifier struct{ key, value string }
	var qualifiers []qualifier
	add := func(key, value string) error {
		if value == "" {
			return nil
		}
		if strings.ContainsAny(value, "\"\\") || strings.ContainsFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return fmt.Errorf("invalid %s filter %q", key, value)
		}
		qualifiers = append(qualifiers, qualifier{key, pullSearchQuote(value)})
		return nil
	}
	var is, state string
	switch opts.State {
	case "open", "closed":
		state = opts.State
	case "merged":
		is = "merged"
	case "", "all":
	default:
		return "", fmt.Errorf("invalid state: %s", opts.State)
	}
	for _, step := range []struct{ key, value string }{
		{"assignee", opts.Assignee}, {"author", opts.Author}, {"base", opts.Base}, {"head", opts.Head},
		{"is", is}, {"repo", repo}, {"state", state}, {"type", "pr"},
	} {
		if err := add(step.key, step.value); err != nil {
			return "", err
		}
	}
	if opts.Draft != nil {
		qualifiers = append(qualifiers, qualifier{"draft", strconv.FormatBool(*opts.Draft)})
	}
	labels := slices.Clone(opts.Labels)
	sort.Strings(labels)
	for _, label := range labels {
		if err := add("label", label); err != nil {
			return "", err
		}
	}
	sort.SliceStable(qualifiers, func(i, j int) bool { return qualifiers[i].key < qualifiers[j].key })
	parts := make([]string, 0, len(qualifiers)+1)
	if keywords := strings.TrimSpace(opts.Search); keywords != "" {
		grouped, err := groupKeywords(keywords)
		if err != nil {
			return "", err
		}
		parts = append(parts, grouped)
	}
	for _, q := range qualifiers {
		parts = append(parts, q.key+":"+q.value)
	}
	return strings.Join(parts, " "), nil
}

// groupKeywords returns free search text unchanged, or wrapped in
// parentheses when it uses boolean operators or parentheses (as gh's
// advanced search string does), after checking that parentheses balance.
func groupKeywords(keywords string) (string, error) {
	// An unterminated quote or unbalanced parenthesis would swallow or
	// regroup the repo: qualifier that follows the keywords.
	if err := checkSearchGrouping(keywords); err != nil {
		return "", err
	}
	operator := strings.ContainsAny(keywords, "()")
	for _, word := range strings.Fields(keywords) {
		switch strings.ToUpper(strings.Trim(word, "\"'")) {
		case "OR", "AND", "NOT":
			operator = true
		}
	}
	if operator {
		return "( " + keywords + " )", nil
	}
	return keywords, nil
}

// pullRequest fetches one pull request for PullRequest.
func (p *Provider) pullRequest(ctx context.Context, repo string, number int, fields []string) (*scm.PullRequest, error) {
	owner, name, err := splitRepo(repo)
	if err != nil {
		return nil, err
	}
	if err := validNumber(number); err != nil {
		return nil, err
	}
	fields = withFields(fields, "id", "number")
	fragment, err := pullRequestFragment("pr", fields)
	if err != nil {
		return nil, err
	}
	query := `query PullRequestByNumber($owner: String!, $repo: String!, $pr_number: Int!) {
	repository(owner: $owner, name: $repo) {
		pullRequest(number: $pr_number) { ...pr }
	}
}` + "\n" + fragment
	var data struct {
		Repository struct {
			PullRequest *gqlPullRequest `json:"pullRequest"`
		} `json:"repository"`
	}
	if err := p.graphQL(ctx, query, map[string]any{"owner": owner, "repo": name, "pr_number": number}, &data); err != nil {
		return nil, err
	}
	if data.Repository.PullRequest == nil {
		return nil, &notFoundError{fmt.Sprintf("GraphQL: Could not resolve to a PullRequest with the number of %d. (repository.pullRequest)", number)}
	}
	return p.completePullRequest(ctx, owner, name, data.Repository.PullRequest, fields)
}

// completePullRequest converts a pull request and fetches the remaining
// pages of its comments, reviews and checks, as gh's finder preloads them.
func (p *Provider) completePullRequest(ctx context.Context, owner, name string, g *gqlPullRequest, fields []string) (*scm.PullRequest, error) {
	pr := g.pullRequest()
	if slices.Contains(fields, "comments") {
		cursor := g.Comments.PageInfo
		for page := 0; cursor.HasNextPage && page < nestedPageLimit; page++ {
			var next gqlPullComments
			if err := p.nestedPage(ctx, owner, name, g.Number, "CommentsForPullRequest", "comments", cursor.EndCursor, &next); err != nil {
				return nil, err
			}
			appendComments(&pr, next)
			cursor = next.PageInfo
		}
	}
	if slices.Contains(fields, "reviews") {
		cursor := g.Reviews.PageInfo
		for page := 0; cursor.HasNextPage && page < nestedPageLimit; page++ {
			var next gqlReviews
			if err := p.nestedPage(ctx, owner, name, g.Number, "ReviewsForPullRequest", "reviews", cursor.EndCursor, &next); err != nil {
				return nil, err
			}
			pr.Reviews = appendReviews(pr.Reviews, next)
			cursor = next.PageInfo
		}
	}
	if slices.Contains(fields, "statusCheckRollup") {
		contexts, _ := g.StatusCheckRollup.contexts()
		cursor := contexts.PageInfo
		for page := 0; cursor.HasNextPage && page < nestedPageLimit; page++ {
			checks, next, err := p.checksPage(ctx, owner, name, g.Number, cursor.EndCursor, false)
			if err != nil {
				return nil, err
			}
			pr.StatusCheckRollup = append(pr.StatusCheckRollup, checks...)
			cursor = next
		}
	}
	return &pr, nil
}

// nestedPage fetches the page of a pull request connection ("comments" or
// "reviews") after cursor.
func (p *Provider) nestedPage(ctx context.Context, owner, name string, number int, operation, field, cursor string, out any) error {
	selection := strings.Replace(pullRequestSelections[field], field+"(first:100)", field+"(first:100,after:$endCursor)", 1)
	query := `query ` + operation + `($owner: String!, $repo: String!, $number: Int!, $endCursor: String) {
	repository(owner: $owner, name: $repo) {
		pullRequest(number: $number) { ` + selection + ` }
	}
}`
	var data struct {
		Repository struct {
			PullRequest map[string]json.RawMessage `json:"pullRequest"`
		} `json:"repository"`
	}
	if err := p.graphQL(ctx, query, map[string]any{"owner": owner, "repo": name, "number": number, "endCursor": cursor}, &data); err != nil {
		return err
	}
	raw, ok := data.Repository.PullRequest[field]
	if !ok {
		return fmt.Errorf("GitHub returned no %s page", field)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return errors.New("could not decode GitHub GraphQL response")
	}
	return nil
}

// checksPage fetches one page of the head commit's checks. required adds
// isRequired for the pull request.
func (p *Provider) checksPage(ctx context.Context, owner, name string, number int, cursor string, required bool) ([]scm.Check, pageInfo, error) {
	contexts := checkContextSelection
	if required {
		contexts = strings.Replace(contexts, "description}", "description,isRequired(pullRequestNumber:$number)}", 1)
		contexts = strings.Replace(contexts, "detailsUrl}", "detailsUrl,isRequired(pullRequestNumber:$number)}", 1)
	}
	query := `query PullRequestStatusChecks($owner: String!, $repo: String!, $number: Int!, $endCursor: String) {
	repository(owner: $owner, name: $repo) {
		pullRequest(number: $number) {
			statusCheckRollup:commits(last:1){nodes{commit{statusCheckRollup{contexts(first:100,after:$endCursor){` + contexts + `}}}}}
		}
	}
}`
	variables := map[string]any{"owner": owner, "repo": name, "number": number}
	if cursor != "" {
		variables["endCursor"] = cursor
	}
	var data struct {
		Repository struct {
			PullRequest *struct {
				StatusCheckRollup gqlRollup `json:"statusCheckRollup"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	if err := p.graphQL(ctx, query, variables, &data); err != nil {
		return nil, pageInfo{}, err
	}
	if data.Repository.PullRequest == nil {
		return nil, pageInfo{}, &notFoundError{fmt.Sprintf("GraphQL: Could not resolve to a PullRequest with the number of %d. (repository.pullRequest)", number)}
	}
	page, hasCommit := data.Repository.PullRequest.StatusCheckRollup.contexts()
	if !hasCommit {
		return nil, pageInfo{}, scm.ErrNoCommit
	}
	checks := make([]scm.Check, 0, len(page.Nodes))
	for _, c := range page.Nodes {
		checks = append(checks, c.check())
	}
	return checks, page.PageInfo, nil
}

// pullRequestForBranch implements PullRequestForBranch with gh's finder
// logic: candidates whose head is the branch, open ones first, skipping
// closed and merged ones when the branch is the default branch.
func (p *Provider) pullRequestForBranch(ctx context.Context, repo string, opts scm.PullRequestBranchOptions) (*scm.PullRequest, error) {
	owner, name, err := splitRepo(repo)
	if err != nil {
		return nil, err
	}
	if opts.HeadBranch == "" {
		return nil, errors.New("head branch is required")
	}
	fields := withFields(opts.Fields, "id", "number", "state", "baseRefName", "headRefName", "isCrossRepository", "headRepositoryOwner")
	fragment, err := pullRequestFragment("pr", fields)
	if err != nil {
		return nil, err
	}
	query := `query PullRequestForBranch($owner: String!, $repo: String!, $headRefName: String!, $states: [PullRequestState!]) {
	repository(owner: $owner, name: $repo) {
		pullRequests(headRefName: $headRefName, states: $states, first: 30, orderBy: { field: CREATED_AT, direction: DESC }) {
			nodes { ...pr }
		}
		defaultBranchRef { name }
	}
}` + "\n" + fragment
	variables := map[string]any{"owner": owner, "repo": name, "headRefName": opts.HeadBranch}
	if len(opts.States) > 0 {
		variables["states"] = opts.States
	}
	var data struct {
		Repository struct {
			PullRequests struct {
				Nodes []gqlPullRequest `json:"nodes"`
			} `json:"pullRequests"`
			DefaultBranchRef struct {
				Name string `json:"name"`
			} `json:"defaultBranchRef"`
		} `json:"repository"`
	}
	if err := p.graphQL(ctx, query, variables, &data); err != nil {
		return nil, err
	}
	qualified := opts.HeadBranch
	if opts.HeadOwner != "" {
		qualified = opts.HeadOwner + ":" + opts.HeadBranch
	}
	prs := data.Repository.PullRequests.Nodes
	sort.SliceStable(prs, func(a, b int) bool { return prs[a].State == "OPEN" && prs[b].State != "OPEN" })
	for i := range prs {
		candidate := &prs[i]
		label := candidate.HeadRefName
		if candidate.IsCrossRepository {
			label = candidate.HeadRepositoryOwner.Login + ":" + candidate.HeadRefName
		}
		usable := candidate.State == "OPEN" || data.Repository.DefaultBranchRef.Name != qualified
		if label == qualified && (opts.BaseBranch == "" || candidate.BaseRefName == opts.BaseBranch) && usable {
			return p.completePullRequest(ctx, owner, name, candidate, fields)
		}
	}
	return nil, &notFoundError{fmt.Sprintf("no pull requests found for branch %q", qualified)}
}

// PullRequestDiff implements scm.PullRequestReader with the REST diff and
// patch media types, as gh pr diff does.
func (p *Provider) PullRequestDiff(ctx context.Context, repo string, number int, opts scm.PullRequestDiffOptions) ([]byte, error) {
	endpoint, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	if err := validNumber(number); err != nil {
		return nil, err
	}
	media := "application/vnd.github.v3.diff"
	if opts.Patch {
		media = "application/vnd.github.v3.patch"
	}
	endpoint += "/pulls/" + strconv.Itoa(number)
	client := p.client.CloneWithHeader("Accept", media)
	var diff []byte
	if _, err := client.Do(ctx, http.MethodGet, endpoint, nil, nil, &diff); err != nil {
		return nil, httpError(client, endpoint, err)
	}
	if opts.MaxBytes > 0 && int64(len(diff)) > opts.MaxBytes {
		diff = diff[:opts.MaxBytes]
	}
	return diff, nil
}

// PullRequestFiles implements scm.PullRequestReader with the REST files
// endpoint (at most 3000 files, GitHub's limit).
func (p *Provider) PullRequestFiles(ctx context.Context, repo string, number int) ([]scm.PullRequestFile, error) {
	endpoint, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	if err := validNumber(number); err != nil {
		return nil, err
	}
	endpoint += "/pulls/" + strconv.Itoa(number) + "/files"
	query := url.Values{"per_page": {"100"}}
	var files []scm.PullRequestFile
	for page := 1; page <= 30; page++ {
		query.Set("page", strconv.Itoa(page))
		var batch []struct {
			Filename  string `json:"filename"`
			Status    string `json:"status"`
			Additions int    `json:"additions"`
			Deletions int    `json:"deletions"`
		}
		header, err := p.api(ctx, http.MethodGet, endpoint, query, nil, &batch)
		if err != nil {
			return nil, err
		}
		for _, f := range batch {
			change := strings.ToUpper(f.Status)
			if change == "REMOVED" {
				change = "DELETED"
			}
			files = append(files, scm.PullRequestFile{Path: f.Filename, Additions: f.Additions, Deletions: f.Deletions, ChangeType: change})
		}
		if !hasNext(header) || len(batch) == 0 {
			break
		}
	}
	return files, nil
}

// PullRequestChecks implements scm.PullRequestReader: the head commit's
// check runs and statuses with isRequired for the pull request. A pull
// request without commits returns scm.ErrNoCommit.
func (p *Provider) PullRequestChecks(ctx context.Context, repo string, number int, opts scm.PullRequestChecksOptions) ([]scm.Check, error) {
	owner, name, err := splitRepo(repo)
	if err != nil {
		return nil, err
	}
	if err := validNumber(number); err != nil {
		return nil, err
	}
	var checks []scm.Check
	cursor := ""
	for page := 0; page < nestedPageLimit; page++ {
		batch, next, err := p.checksPage(ctx, owner, name, number, cursor, true)
		if err != nil {
			return nil, err
		}
		checks = append(checks, batch...)
		if !next.HasNextPage || next.EndCursor == "" {
			break
		}
		cursor = next.EndCursor
	}
	if opts.RequiredOnly {
		checks = slices.DeleteFunc(checks, func(c scm.Check) bool { return !c.IsRequired })
	}
	return checks, nil
}

// pullRequestStatus implements PullRequestStatus with gh pr status's
// query: the current branch's pull requests and two searches for the
// viewer, all scoped to repo.
func (p *Provider) pullRequestStatus(ctx context.Context, repo string, opts scm.PullRequestStatusOptions) (*scm.PullRequestStatus, error) {
	owner, name, err := splitRepo(repo)
	if err != nil {
		return nil, err
	}
	var fragments string
	if len(opts.Fields) > 0 {
		pr, err := pullRequestFragment("pr", withFields(opts.Fields, "isCrossRepository", "headRepositoryOwner", "headRefName"))
		if err != nil {
			return nil, err
		}
		fragments = pr + "fragment prWithReviews on PullRequest{...pr}"
	} else {
		fields := []string{"number", "title", "state", "url", "isDraft", "isCrossRepository", "headRefName",
			"headRepositoryOwner", "mergeStateStatus", "requiresStrictStatusChecks", "autoMergeRequest", "statusCheckRollup"}
		if opts.ConflictStatus {
			fields = append(fields, "mergeable")
		}
		pr, err := pullRequestFragment("pr", fields)
		if err != nil {
			return nil, err
		}
		reviews, err := pullRequestFragment("prWithReviews", []string{"reviewDecision", "latestReviews"})
		if err != nil {
			return nil, err
		}
		fragments = pr + strings.Replace(reviews, "PullRequest{", "PullRequest{...pr,", 1)
	}
	query := `query PullRequestStatus($owner: String!, $repo: String!, $headRefName: String!, $viewerQuery: String!, $reviewerQuery: String!, $per_page: Int = 10) {
	repository(owner: $owner, name: $repo) {
		defaultBranchRef { name }
		pullRequests(headRefName: $headRefName, first: $per_page, orderBy: { field: CREATED_AT, direction: DESC }) {
			totalCount
			edges { node { ...prWithReviews } }
		}
	}
	viewerCreated: search(query: $viewerQuery, type: ISSUE, first: $per_page) {
		totalCount: issueCount
		edges { node { ...prWithReviews } }
	}
	reviewRequested: search(query: $reviewerQuery, type: ISSUE, first: $per_page) {
		totalCount: issueCount
		edges { node { ...pr } }
	}
}` + "\n" + fragments
	username := "@me"
	if host := p.forge.webHost; host != "github.com" && !strings.HasSuffix(host, ".ghe.com") {
		// GitHub Enterprise Server versions before @me support need the
		// login, as gh resolves it.
		viewer, err := p.Viewer(ctx)
		if err != nil {
			return nil, err
		}
		username = viewer.Login
	}
	full := owner + "/" + name
	variables := map[string]any{
		"owner": owner, "repo": name, "headRefName": opts.CurrentBranch,
		"viewerQuery":   fmt.Sprintf("repo:%s state:open is:pr author:%s", full, username),
		"reviewerQuery": fmt.Sprintf("repo:%s state:open review-requested:%s", full, username),
	}
	if opts.Limit > 0 {
		variables["per_page"] = min(opts.Limit, 100)
	}
	type edges struct {
		TotalCount int `json:"totalCount"`
		Edges      []struct {
			Node gqlPullRequest `json:"node"`
		} `json:"edges"`
	}
	var data struct {
		Repository struct {
			DefaultBranchRef struct {
				Name string `json:"name"`
			} `json:"defaultBranchRef"`
			PullRequests edges `json:"pullRequests"`
		} `json:"repository"`
		ViewerCreated   edges `json:"viewerCreated"`
		ReviewRequested edges `json:"reviewRequested"`
	}
	if err := p.graphQL(ctx, query, variables, &data); err != nil {
		return nil, err
	}
	status := &scm.PullRequestStatus{
		DefaultBranch:        data.Repository.DefaultBranchRef.Name,
		CreatedByViewerCount: data.ViewerCreated.TotalCount,
		ReviewRequestedCount: data.ReviewRequested.TotalCount,
	}
	for i := range data.ViewerCreated.Edges {
		status.CreatedByViewer = append(status.CreatedByViewer, data.ViewerCreated.Edges[i].Node.pullRequest())
	}
	for i := range data.ReviewRequested.Edges {
		status.ReviewRequested = append(status.ReviewRequested, data.ReviewRequested.Edges[i].Node.pullRequest())
	}
	qualified := opts.CurrentBranch
	if opts.HeadOwner != "" {
		qualified = opts.HeadOwner + ":" + opts.CurrentBranch
	}
	if opts.CurrentBranch != "" {
		for i := range data.Repository.PullRequests.Edges {
			pr := data.Repository.PullRequests.Edges[i].Node.pullRequest()
			if pr.HeadLabel() == qualified {
				status.CurrentPR = &pr
				break
			}
		}
	}
	return status, nil
}

// Tokens without access to Projects (a classic token without read:project,
// or a GitHub App without the projects permission) fail any query that
// selects projectItems. gh fetches project items separately and ignores
// that failure, so a pull request still shows with no projects. The
// methods below retry once without projectItems in that case.

func withoutProjectItems(fields []string) ([]string, bool) {
	if !slices.Contains(fields, "projectItems") {
		return fields, false
	}
	return slices.DeleteFunc(slices.Clone(fields), func(f string) bool { return f == "projectItems" }), true
}

// ListPullRequests implements scm.PullRequestReader.
func (p *Provider) ListPullRequests(ctx context.Context, repo string, opts scm.PullRequestListOptions) (*scm.PullRequestList, error) {
	list, err := p.listPullRequests(ctx, repo, opts)
	if fields, ok := withoutProjectItems(opts.Fields); ok && err != nil && projectsIgnorable(err) {
		opts.Fields = fields
		return p.listPullRequests(ctx, repo, opts)
	}
	return list, err
}

// PullRequest implements scm.PullRequestReader.
func (p *Provider) PullRequest(ctx context.Context, repo string, number int, fields []string) (*scm.PullRequest, error) {
	pr, err := p.pullRequest(ctx, repo, number, fields)
	if reduced, ok := withoutProjectItems(fields); ok && err != nil && projectsIgnorable(err) {
		return p.pullRequest(ctx, repo, number, reduced)
	}
	return pr, err
}

// PullRequestForBranch implements scm.PullRequestReader.
func (p *Provider) PullRequestForBranch(ctx context.Context, repo string, opts scm.PullRequestBranchOptions) (*scm.PullRequest, error) {
	pr, err := p.pullRequestForBranch(ctx, repo, opts)
	if fields, ok := withoutProjectItems(opts.Fields); ok && err != nil && projectsIgnorable(err) {
		opts.Fields = fields
		return p.pullRequestForBranch(ctx, repo, opts)
	}
	return pr, err
}

// PullRequestStatus implements scm.PullRequestReader.
func (p *Provider) PullRequestStatus(ctx context.Context, repo string, opts scm.PullRequestStatusOptions) (*scm.PullRequestStatus, error) {
	status, err := p.pullRequestStatus(ctx, repo, opts)
	if fields, ok := withoutProjectItems(opts.Fields); ok && err != nil && projectsIgnorable(err) {
		opts.Fields = fields
		return p.pullRequestStatus(ctx, repo, opts)
	}
	return status, err
}
