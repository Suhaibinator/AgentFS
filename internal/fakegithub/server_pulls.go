package fakegithub

import (
	"fmt"
	"time"
)

// Owner: group G1 (pr-read). Register read handlers for pull requests,
// reviews (reads), checks and statuses here, for example
//
//	HandleGraphQL("PullRequestList", func(s *Server, q string, v map[string]any) (any, error) { ... })
//	HandleREST("GET /repos/{owner}/{repo}/pulls/{number}", ...)
//
// Render GitHub's wire format from the model; never return scm types.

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
	ReviewRequests      []string
	Milestone           string
	Additions           int
	Deletions           int
	Files               []PullFile
	// Diff is the unified diff served for the diff media type.
	Diff string
	// Patch is the format-patch series served for the patch media type.
	Patch               string
	Mergeable           string // MERGEABLE, CONFLICTING or UNKNOWN
	MergeStateStatus    string
	ReviewDecision      string
	MaintainerCanModify bool
	CreatedAt           time.Time
	UpdatedAt           time.Time
	ClosedAt            *time.Time
	MergedAt            *time.Time
	MergedBy            string
	MergeCommitSHA      string
}

// PullFile is a changed file.
type PullFile struct {
	Path                 string
	Additions, Deletions int
	Status               string // added, modified, removed, renamed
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
}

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
