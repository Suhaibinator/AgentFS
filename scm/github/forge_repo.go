package github

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
)

// Owner: foundation (repository metadata used for resolution); group G3
// extends Repository for gh repo view fields such as the README.

type restRepository struct {
	NodeID        string          `json:"node_id"`
	Name          string          `json:"name"`
	FullName      string          `json:"full_name"`
	Owner         restUser        `json:"owner"`
	Description   string          `json:"description"`
	HTMLURL       string          `json:"html_url"`
	Homepage      string          `json:"homepage"`
	Private       bool            `json:"private"`
	Archived      bool            `json:"archived"`
	Fork          bool            `json:"fork"`
	Visibility    string          `json:"visibility"`
	DefaultBranch string          `json:"default_branch"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
	PushedAt      string          `json:"pushed_at"`
	Stargazers    int             `json:"stargazers_count"`
	Forks         int             `json:"forks_count"`
	Parent        *restRepository `json:"parent"`
	Permissions   *struct {
		Admin    bool `json:"admin"`
		Maintain bool `json:"maintain"`
		Push     bool `json:"push"`
		Triage   bool `json:"triage"`
		Pull     bool `json:"pull"`
	} `json:"permissions"`
	AllowMergeCommit *bool `json:"allow_merge_commit"`
	AllowSquashMerge *bool `json:"allow_squash_merge"`
	AllowRebaseMerge *bool `json:"allow_rebase_merge"`
}

// Repository implements scm.Forge with the REST repository endpoint.
func (p *Provider) Repository(ctx context.Context, repo string, fields []string) (*scm.Repository, error) {
	endpoint, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	var result restRepository
	if _, err := p.api(ctx, http.MethodGet, endpoint, nil, nil, &result); err != nil {
		return nil, err
	}
	out := &scm.Repository{
		ID: result.NodeID, Name: result.Name, NameWithOwner: result.FullName,
		Owner:       scm.RepositoryUser{ID: result.Owner.NodeID, Login: result.Owner.Login},
		Description: result.Description, URL: result.HTMLURL, HomepageURL: result.Homepage,
		IsPrivate: result.Private, IsArchived: result.Archived, IsFork: result.Fork,
		Visibility:       strings.ToUpper(result.Visibility),
		DefaultBranchRef: scm.BranchRef{Name: result.DefaultBranch},
		CreatedAt:        result.CreatedAt, UpdatedAt: result.UpdatedAt, PushedAt: apiTime(result.PushedAt),
		StargazerCount: result.Stargazers, ForkCount: result.Forks,
	}
	if out.Visibility == "" {
		out.Visibility = "PUBLIC"
		if result.Private {
			out.Visibility = "PRIVATE"
		}
	}
	if result.Parent != nil {
		out.Parent = &scm.RepositoryUserRef{ID: result.Parent.NodeID, Name: result.Parent.Name,
			Owner: scm.RepositoryUser{ID: result.Parent.Owner.NodeID, Login: result.Parent.Owner.Login}}
	}
	if perms := result.Permissions; perms != nil {
		switch {
		case perms.Admin:
			out.ViewerPermission = "ADMIN"
		case perms.Maintain:
			out.ViewerPermission = "MAINTAIN"
		case perms.Push:
			out.ViewerPermission = "WRITE"
		case perms.Triage:
			out.ViewerPermission = "TRIAGE"
		case perms.Pull:
			out.ViewerPermission = "READ"
		}
	}
	for method, allowed := range map[string]*bool{"merge": result.AllowMergeCommit, "squash": result.AllowSquashMerge, "rebase": result.AllowRebaseMerge} {
		if allowed != nil && *allowed {
			out.MergeMethods = append(out.MergeMethods, method)
		}
	}
	slices.Sort(out.MergeMethods)
	return out, nil
}
