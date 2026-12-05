package github

// Owner: group G3 (gh repo view). The GraphQL selection ports GitHub CLI
// v2.106.1's api.RepositoryGraphQL and the README request its
// RepositoryReadme (MIT License, Copyright (c) 2019 GitHub Inc.,
// github.com/cli/cli api/query_builder.go and pkg/cmd/repo/view/http.go).

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/Suhaibinator/AgentFS/scm"
)

var _ scm.RepositoryViewer = (*Provider)(nil)

// repositorySelection builds the GraphQL selection for gh repo view --json
// fields. Unknown names are left out; the gh command validates them.
func repositorySelection(fields []string) string {
	var q []string
	seen := map[string]bool{}
	for _, field := range fields {
		if seen[field] {
			continue
		}
		seen[field] = true
		switch field {
		case "codeOfConduct":
			q = append(q, "codeOfConduct{key,name,url}")
		case "contactLinks":
			q = append(q, "contactLinks{about,name,url}")
		case "fundingLinks":
			q = append(q, "fundingLinks{platform,url}")
		case "licenseInfo":
			q = append(q, "licenseInfo{key,name,nickname}")
		case "owner":
			q = append(q, "owner{id,login}")
		case "parent":
			q = append(q, "parent{id,name,owner{id,login}}")
		case "templateRepository":
			q = append(q, "templateRepository{id,name,owner{id,login}}")
		case "repositoryTopics":
			q = append(q, "repositoryTopics(first:100){nodes{topic{name}}}")
		case "issueTemplates":
			q = append(q, "issueTemplates{name,title,body,about}")
		case "pullRequestTemplates":
			q = append(q, "pullRequestTemplates{body,filename}")
		case "labels":
			q = append(q, "labels(first:100){nodes{id,color,name,description}}")
		case "languages":
			q = append(q, "languages(first:100){edges{size,node{name}}}")
		case "primaryLanguage":
			q = append(q, "primaryLanguage{name}")
		case "latestRelease":
			q = append(q, "latestRelease{publishedAt,tagName,name,url}")
		case "milestones":
			q = append(q, "milestones(first:100,states:OPEN){nodes{number,title,description,dueOn}}")
		case "assignableUsers":
			q = append(q, "assignableUsers(first:100){nodes{id,login,name}}")
		case "mentionableUsers":
			q = append(q, "mentionableUsers(first:100){nodes{id,login,name}}")
		case "projects":
			q = append(q, "projects(first:100,states:OPEN){nodes{id,name,number,body,resourcePath}}")
		case "projectsV2":
			q = append(q, `projectsV2(first:100,query:"is:open"){nodes{id,number,title,resourcePath,closed,url}}`)
		case "watchers":
			q = append(q, "watchers{totalCount}")
		case "issues":
			q = append(q, "issues(states:OPEN){totalCount}")
		case "pullRequests":
			q = append(q, "pullRequests(states:OPEN){totalCount}")
		case "defaultBranchRef":
			q = append(q, "defaultBranchRef{name}")
		case "id", "name", "nameWithOwner", "description", "homepageUrl", "openGraphImageUrl",
			"usesCustomOpenGraphImage", "url", "sshUrl", "mirrorUrl", "securityPolicyUrl", "createdAt",
			"pushedAt", "updatedAt", "archivedAt", "isBlankIssuesEnabled", "isSecurityPolicyEnabled",
			"hasIssuesEnabled", "hasProjectsEnabled", "hasWikiEnabled", "hasDiscussionsEnabled",
			"mergeCommitAllowed", "squashMergeAllowed", "rebaseMergeAllowed", "forkCount", "stargazerCount",
			"deleteBranchOnMerge", "diskUsage", "isArchived", "isEmpty", "isFork", "isInOrganization",
			"isMirror", "isPrivate", "visibility", "isTemplate", "isUserConfigurationRepository",
			"viewerCanAdminister", "viewerDefaultCommitEmail", "viewerDefaultMergeMethod", "viewerHasStarred",
			"viewerPermission", "viewerPossibleCommitEmails", "viewerSubscription":
			q = append(q, field)
		}
	}
	return strings.Join(q, ",")
}

// gqlRepository is the GraphQL wire shape of a repository.
type gqlRepository struct {
	scm.Repository
	Parent             *scm.RepositoryUserRef `json:"parent"`
	TemplateRepository *scm.RepositoryUserRef `json:"templateRepository"`
	RepositoryTopics   struct {
		Nodes []struct {
			Topic scm.RepositoryTopic `json:"topic"`
		} `json:"nodes"`
	} `json:"repositoryTopics"`
	Languages struct {
		Edges []scm.RepositoryLanguageEdge `json:"edges"`
	} `json:"languages"`
	Labels struct {
		Nodes []scm.Label `json:"nodes"`
	} `json:"labels"`
	Milestones struct {
		Nodes []scm.Milestone `json:"nodes"`
	} `json:"milestones"`
	AssignableUsers struct {
		Nodes []scm.IssueUser `json:"nodes"`
	} `json:"assignableUsers"`
	MentionableUsers struct {
		Nodes []scm.IssueUser `json:"nodes"`
	} `json:"mentionableUsers"`
	Projects struct {
		Nodes []scm.RepositoryProject `json:"nodes"`
	} `json:"projects"`
	ProjectsV2 struct {
		Nodes []scm.RepositoryProjectV2 `json:"nodes"`
	} `json:"projectsV2"`
}

// RepositoryView implements scm.RepositoryViewer with gh's RepositoryInfo
// query, named RepositoryView here.
func (p *Provider) RepositoryView(ctx context.Context, repo string, fields []string) (*scm.Repository, error) {
	owner, name, err := splitRepo(repo)
	if err != nil {
		return nil, err
	}
	if len(fields) == 0 {
		fields = []string{"name", "owner", "description"}
	}
	query := fmt.Sprintf(`query RepositoryView($owner: String!, $name: String!) {
	repository(owner: $owner, name: $name) {%s}
}`, repositorySelection(fields))
	var response struct {
		Repository *gqlRepository `json:"repository"`
	}
	if err := p.graphQL(ctx, query, map[string]any{"owner": owner, "name": name}, &response); err != nil {
		return nil, err
	}
	if response.Repository == nil {
		// GitHub may answer a token without access with null and no error.
		return nil, &GraphQLError{Errors: []GraphQLErrorItem{{Type: "NOT_FOUND",
			Message: fmt.Sprintf("Could not resolve to a Repository with the name '%s/%s'.", owner, name)}}}
	}
	wire := response.Repository
	out := wire.Repository
	out.Parent, out.TemplateRepository = wire.Parent, wire.TemplateRepository
	for _, n := range wire.RepositoryTopics.Nodes {
		out.RepositoryTopics = append(out.RepositoryTopics, n.Topic)
	}
	out.Languages = nonNil(wire.Languages.Edges)
	out.Labels = nonNil(wire.Labels.Nodes)
	out.Milestones = nonNil(wire.Milestones.Nodes)
	out.AssignableUsers = nonNil(wire.AssignableUsers.Nodes)
	out.MentionableUsers = nonNil(wire.MentionableUsers.Nodes)
	out.Projects = nonNil(wire.Projects.Nodes)
	out.ProjectsV2.Nodes = nonNil(wire.ProjectsV2.Nodes)
	if out.ContactLinks == nil {
		out.ContactLinks = []scm.RepositoryContactLink{}
	}
	if out.FundingLinks == nil {
		out.FundingLinks = []scm.RepositoryFundingLink{}
	}
	if out.IssueTemplates == nil {
		out.IssueTemplates = []scm.RepositoryIssueTemplate{}
	}
	if out.PullRequestTemplates == nil {
		out.PullRequestTemplates = []scm.RepositoryPullTemplate{}
	}
	if out.ViewerPossibleCommitEmails == nil {
		out.ViewerPossibleCommitEmails = []string{}
	}
	return &out, nil
}

func nonNil[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

// maxReadmeBytes bounds a decoded README.
const maxReadmeBytes = 8 << 20

// Readme implements scm.RepositoryViewer with the REST readme endpoint.
func (p *Provider) Readme(ctx context.Context, repo, ref string) (*scm.Readme, error) {
	endpoint, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	var query url.Values
	if ref != "" {
		if strings.ContainsAny(ref, "\x00\r\n") {
			return nil, errors.New("invalid branch name")
		}
		query = url.Values{"ref": {ref}}
	}
	var response struct {
		Name     string `json:"name"`
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
		HTMLURL  string `json:"html_url"`
	}
	if _, err := p.api(ctx, http.MethodGet, endpoint+"/readme", query, nil, &response); err != nil {
		return nil, err
	}
	if response.Encoding != "" && response.Encoding != "base64" {
		return nil, fmt.Errorf("unsupported README encoding %q", response.Encoding)
	}
	if base64.StdEncoding.DecodedLen(len(response.Content)) > maxReadmeBytes+3 {
		return nil, fmt.Errorf("README exceeds %d bytes", maxReadmeBytes)
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.NewReplacer("\n", "", "\r", "").Replace(response.Content))
	if err != nil {
		return nil, fmt.Errorf("failed to decode readme: %w", err)
	}
	return &scm.Readme{Filename: response.Name, Content: string(decoded), URL: response.HTMLURL}, nil
}
