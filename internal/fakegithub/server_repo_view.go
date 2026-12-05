package fakegithub

import (
	"encoding/base64"
	"net/http"
	"sort"
	"strings"
	"sync"
)

// Owner: group G3 (gh repo view). The README endpoint and the
// RepositoryView GraphQL operation.

// RepoView holds repository attributes that only gh repo view reads.
type RepoView struct {
	Homepage string
	// Readmes maps a ref ("" for the default branch) to a README.
	Readmes map[string]Readme
	Topics  []string
	// Languages maps language names to sizes in bytes; PrimaryLanguage is
	// one of them.
	Languages       map[string]int
	PrimaryLanguage string
	License         string // SPDX key such as "mit"
	Watchers        int
	Stars           int
	Forks           int
}

// Readme is a README file.
type Readme struct {
	Name, Content string
}

var repoViews sync.Map // *Repo -> *RepoView

// RepoView returns repo's view attributes. Change them before requests start
// or with the lock held.
func (s *Server) RepoView(repo *Repo) *RepoView {
	v, _ := repoViews.LoadOrStore(repo, &RepoView{Readmes: map[string]Readme{}})
	return v.(*RepoView)
}

// SetReadme sets the README at ref ("" for the default branch).
func (s *Server) SetReadme(repo *Repo, ref, name, content string) {
	s.RepoView(repo).Readmes[ref] = Readme{Name: name, Content: content}
}

// RepoGraphQL renders a repository with every field gh repo view can
// select.
func (s *Server) RepoGraphQL(repo *Repo) map[string]any {
	view := s.RepoView(repo)
	owner := s.User(repo.Owner)
	visibility := "PUBLIC"
	if repo.Private {
		visibility = "PRIVATE"
	}
	permission := strings.ToUpper(repo.Permission)
	if permission == "" {
		permission = "READ"
	}
	var parent any
	if repo.Parent != nil {
		parentOwner := s.User(repo.Parent.Owner)
		parent = map[string]any{"id": repo.Parent.NodeID(), "name": repo.Parent.Name, "owner": map[string]any{"id": parentOwner.NodeID(), "login": parentOwner.Login}}
	}
	topics := []map[string]any{}
	for _, t := range view.Topics {
		topics = append(topics, map[string]any{"topic": map[string]any{"name": t}})
	}
	languages := []map[string]any{}
	names := make([]string, 0, len(view.Languages))
	for name := range view.Languages {
		names = append(names, name)
	}
	sort.Slice(names, func(a, b int) bool {
		return view.Languages[names[a]] > view.Languages[names[b]] || (view.Languages[names[a]] == view.Languages[names[b]] && names[a] < names[b])
	})
	for _, name := range names {
		languages = append(languages, map[string]any{"size": view.Languages[name], "node": map[string]any{"name": name}})
	}
	var primary, license any
	if view.PrimaryLanguage != "" {
		primary = map[string]any{"name": view.PrimaryLanguage}
	}
	if view.License != "" {
		license = map[string]any{"key": view.License, "name": strings.ToUpper(view.License) + " License", "nickname": nil}
	}
	labels := []map[string]any{}
	for _, l := range s.IssueSettings(repo).Labels {
		labels = append(labels, map[string]any{"id": issueLabelNodeID(repo, l.Name), "color": l.Color, "name": l.Name, "description": l.Description})
	}
	milestones := []map[string]any{}
	for _, m := range s.IssueSettings(repo).Milestones {
		if m.State == "OPEN" {
			milestones = append(milestones, map[string]any{"number": m.Number, "title": m.Title, "description": m.Description, "dueOn": OptionalTime(m.DueOn)})
		}
	}
	openIssues, openPulls := 0, 0
	for _, i := range repo.Issues {
		if i.State == "OPEN" {
			openIssues++
		}
	}
	for _, p := range repo.Pulls {
		if p.State == "OPEN" {
			openPulls++
		}
	}
	viewer := s.ViewerUser()
	users := map[string]any{"nodes": []map[string]any{{"id": owner.NodeID(), "login": owner.Login, "name": owner.Name}}}
	var archivedAt any
	if repo.Archived {
		archivedAt = Time(repo.CreatedAt)
	}
	return map[string]any{
		"id": repo.NodeID(), "name": repo.Name, "nameWithOwner": repo.FullName(),
		"owner": map[string]any{"id": owner.NodeID(), "login": owner.Login}, "parent": parent, "templateRepository": nil,
		"description": repo.Description, "homepageUrl": view.Homepage,
		"openGraphImageUrl": "https://opengraph.githubassets.com/1/" + repo.FullName(), "usesCustomOpenGraphImage": false,
		"url": s.WebURL(repo.FullName()), "sshUrl": "git@" + s.WebHost + ":" + repo.FullName() + ".git",
		"mirrorUrl": nil, "securityPolicyUrl": s.WebURL(repo.FullName() + "/security/policy"),
		"createdAt": Time(repo.CreatedAt), "pushedAt": Time(repo.CreatedAt), "updatedAt": Time(repo.CreatedAt), "archivedAt": archivedAt,
		"isBlankIssuesEnabled": true, "isSecurityPolicyEnabled": false, "hasIssuesEnabled": !s.IssueSettings(repo).Disabled,
		"hasProjectsEnabled": true, "hasWikiEnabled": true, "hasDiscussionsEnabled": false,
		"mergeCommitAllowed": true, "squashMergeAllowed": true, "rebaseMergeAllowed": true,
		"forkCount": view.Forks, "stargazerCount": view.Stars, "watchers": map[string]any{"totalCount": view.Watchers},
		"issues": map[string]any{"totalCount": openIssues}, "pullRequests": map[string]any{"totalCount": openPulls},
		"codeOfConduct": nil, "contactLinks": []any{}, "defaultBranchRef": map[string]any{"name": repo.DefaultBranch},
		"deleteBranchOnMerge": false, "diskUsage": 42, "fundingLinks": []any{}, "isArchived": repo.Archived,
		"isEmpty": false, "isFork": repo.Fork, "isInOrganization": owner.Type == "Organization", "isMirror": false,
		"isPrivate": repo.Private, "visibility": visibility, "isTemplate": false, "isUserConfigurationRepository": false,
		"licenseInfo": license, "viewerCanAdminister": permission == "ADMIN",
		"viewerDefaultCommitEmail": viewer.Login + "@users.noreply.github.com", "viewerDefaultMergeMethod": "MERGE",
		"viewerHasStarred": false, "viewerPermission": permission,
		"viewerPossibleCommitEmails": []string{viewer.Login + "@users.noreply.github.com"}, "viewerSubscription": "SUBSCRIBED",
		"repositoryTopics": map[string]any{"nodes": topics}, "primaryLanguage": primary,
		"languages": map[string]any{"edges": languages}, "issueTemplates": []any{}, "pullRequestTemplates": []any{},
		"labels": map[string]any{"nodes": labels}, "milestones": map[string]any{"nodes": milestones}, "latestRelease": nil,
		"assignableUsers": users, "mentionableUsers": users,
		"projects": map[string]any{"nodes": []any{}}, "projectsV2": map[string]any{"nodes": []any{}},
	}
}

func init() {
	HandleGraphQL("RepositoryView", func(s *Server, _ string, v map[string]any) (any, error) {
		repo, err := s.RepoFromVariables(v)
		if err != nil {
			return map[string]any{"repository": nil}, err
		}
		return map[string]any{"repository": s.RepoGraphQL(repo)}, nil
	})
	HandleREST("GET /repos/{owner}/{repo}/readme", func(s *Server, w http.ResponseWriter, r *http.Request) {
		repo := s.RepoFromPath(w, r)
		if repo == nil {
			return
		}
		ref := r.URL.Query().Get("ref")
		if ref == repo.DefaultBranch {
			ref = ""
		}
		readme, ok := s.RepoView(repo).Readmes[ref]
		if !ok {
			NotFound(w)
			return
		}
		path := "blob/" + repo.DefaultBranch + "/" + readme.Name
		if ref != "" {
			path = "blob/" + ref + "/" + readme.Name
		}
		WriteJSON(w, http.StatusOK, map[string]any{
			"name": readme.Name, "path": readme.Name, "encoding": "base64",
			"content":  base64.StdEncoding.EncodeToString([]byte(readme.Content)),
			"html_url": s.WebURL(repo.FullName() + "/" + path),
		})
	})
}
