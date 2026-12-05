package fakegithub

import (
	"fmt"
	"net/http"
	"strings"
	"time"
)

// User is an account. Type is "User", "Bot" or "Organization".
type User struct {
	ID    int64
	Login string
	Name  string
	Type  string
}

// NodeID returns a GraphQL node ID.
func (u *User) NodeID() string { return fmt.Sprintf("U_%d", u.ID) }

// REST renders the REST user object.
func (u *User) REST() map[string]any {
	return map[string]any{"login": u.Login, "id": u.ID, "node_id": u.NodeID(), "name": u.Name, "type": u.Type}
}

// Repo is a repository and all of its issues, pull requests, comments,
// checks and runs. Issues and pull requests share Numbers.
type Repo struct {
	ID            int64
	Owner, Name   string
	Description   string
	Private       bool
	Archived      bool
	Fork          bool
	Parent        *Repo
	DefaultBranch string
	// Branches maps branch names to head commit SHAs.
	Branches map[string]string
	// Permission is the viewer's permission: admin, maintain, write, triage
	// or read.
	Permission string
	CreatedAt  time.Time

	nextNumber int
	Pulls      map[int]*Pull
	Issues     map[int]*Issue
	// Comments are conversation comments keyed by issue or PR number.
	Comments map[int][]*Comment
	// Reviews are pull request reviews keyed by PR number.
	Reviews map[int][]*Review
	// Checks are check runs and statuses keyed by commit SHA.
	Checks    map[string][]*Check
	Workflows []*Workflow
	Runs      []*Run
}

// FullName returns "owner/name".
func (r *Repo) FullName() string { return r.Owner + "/" + r.Name }

// NodeID returns a GraphQL node ID.
func (r *Repo) NodeID() string { return fmt.Sprintf("R_%d", r.ID) }

// NextNumber allocates an issue or pull request number.
func (r *Repo) NextNumber() int {
	r.nextNumber++
	return r.nextNumber
}

// AddUser adds or returns an account.
func (s *Server) AddUser(login, name string) *User {
	return s.addActor(login, name, "User")
}

// AddBot adds a bot account such as "app[bot]".
func (s *Server) AddBot(login string) *User {
	return s.addActor(login, "", "Bot")
}

func (s *Server) addActor(login, name, kind string) *User {
	if u := s.Users[strings.ToLower(login)]; u != nil {
		return u
	}
	u := &User{ID: s.NextID(), Login: login, Name: name, Type: kind}
	s.Users[strings.ToLower(login)] = u
	return u
}

// User returns an account by login, or nil.
func (s *Server) User(login string) *User { return s.Users[strings.ToLower(login)] }

// ViewerUser returns the authenticated account.
func (s *Server) ViewerUser() *User { return s.User(s.Viewer) }

// AddRepo adds a repository with a main branch.
func (s *Server) AddRepo(owner, name string) *Repo {
	s.addActor(owner, "", "User")
	r := &Repo{
		ID: s.NextID(), Owner: owner, Name: name, DefaultBranch: "main",
		Branches: map[string]string{"main": strings.Repeat("a", 40)}, Permission: "admin",
		CreatedAt: s.now, Pulls: map[int]*Pull{}, Issues: map[int]*Issue{},
		Comments: map[int][]*Comment{}, Reviews: map[int][]*Review{}, Checks: map[string][]*Check{},
	}
	s.Repos[strings.ToLower(r.FullName())] = r
	return r
}

// Repo returns a repository by "owner/name", or nil.
func (s *Server) Repo(fullName string) *Repo { return s.Repos[strings.ToLower(fullName)] }

// repoFromPath resolves the {owner} and {repo} path values, writing a 404
// when the repository is unknown.
func (s *Server) repoFromPath(w http.ResponseWriter, r *http.Request) *Repo {
	repo := s.Repo(r.PathValue("owner") + "/" + r.PathValue("repo"))
	if repo == nil {
		NotFound(w)
	}
	return repo
}

// RepoFromPath is repoFromPath for domain handlers.
func (s *Server) RepoFromPath(w http.ResponseWriter, r *http.Request) *Repo {
	return s.repoFromPath(w, r)
}

// RepoFromVariables resolves GraphQL "owner" and "repo" (or "name")
// variables.
func (s *Server) RepoFromVariables(variables map[string]any) (*Repo, error) {
	owner, _ := variables["owner"].(string)
	name, _ := variables["repo"].(string)
	if name == "" {
		name, _ = variables["name"].(string)
	}
	repo := s.Repo(owner + "/" + name)
	if repo == nil {
		return nil, GraphQLErrors{{Type: "NOT_FOUND", Message: fmt.Sprintf("Could not resolve to a Repository with the name '%s/%s'.", owner, name), Path: []any{"repository"}}}
	}
	return repo, nil
}

// Time formats a timestamp as GitHub does.
func Time(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// OptionalTime formats an optional timestamp, or returns nil.
func OptionalTime(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return Time(*t)
}
