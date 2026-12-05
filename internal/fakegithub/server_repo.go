package fakegithub

import (
	"net/http"
	"strings"
)

// Owner: foundation. Accounts and repository metadata; group G3 extends
// these handlers for gh repo view (README and GraphQL fields).

func init() {
	HandleREST("GET /user", func(s *Server, w http.ResponseWriter, r *http.Request) {
		if s.AppSlug != "" {
			writeJSON(w, http.StatusForbidden, map[string]string{"message": "Resource not accessible by integration"})
			return
		}
		user := s.ViewerUser()
		if user == nil {
			NotFound(w)
			return
		}
		writeJSON(w, http.StatusOK, user.REST())
	})
	HandleREST("GET /repos/{owner}/{repo}", func(s *Server, w http.ResponseWriter, r *http.Request) {
		repo := s.repoFromPath(w, r)
		if repo == nil {
			return
		}
		writeJSON(w, http.StatusOK, s.RepoREST(repo))
	})
}

// RepoREST renders the REST repository object.
func (s *Server) RepoREST(repo *Repo) map[string]any {
	owner := s.User(repo.Owner)
	visibility := "public"
	if repo.Private {
		visibility = "private"
	}
	perm := map[string]bool{"admin": false, "maintain": false, "push": false, "triage": false, "pull": true}
	switch strings.ToLower(repo.Permission) {
	case "admin":
		perm["admin"], perm["maintain"], perm["push"], perm["triage"] = true, true, true, true
	case "maintain":
		perm["maintain"], perm["push"], perm["triage"] = true, true, true
	case "write":
		perm["push"], perm["triage"] = true, true
	case "triage":
		perm["triage"] = true
	}
	out := map[string]any{
		"id": repo.ID, "node_id": repo.NodeID(), "name": repo.Name, "full_name": repo.FullName(),
		"owner": owner.REST(), "description": repo.Description, "html_url": s.WebURL(repo.FullName()),
		"homepage": "", "private": repo.Private, "archived": repo.Archived, "fork": repo.Fork,
		"visibility": visibility, "default_branch": repo.DefaultBranch,
		"created_at": Time(repo.CreatedAt), "updated_at": Time(repo.CreatedAt), "pushed_at": Time(repo.CreatedAt),
		"stargazers_count": 0, "forks_count": 0, "permissions": perm,
		"allow_merge_commit": true, "allow_squash_merge": true, "allow_rebase_merge": true,
	}
	if repo.Parent != nil {
		out["parent"] = s.RepoREST(repo.Parent)
	}
	return out
}
