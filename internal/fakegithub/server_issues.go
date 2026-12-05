package fakegithub

import (
	"fmt"
	"time"
)

// Owner: group G3 (issues). Register issue handlers here.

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
}

// NodeID returns a GraphQL node ID.
func (i *Issue) NodeID(repo *Repo) string { return fmt.Sprintf("I_%d_%d", repo.ID, i.Number) }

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
