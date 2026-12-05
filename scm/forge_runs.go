package scm

import (
	"context"
	"time"
)

// RunReader reads GitHub Actions workflow runs, jobs and logs.
// Owner: group G4 (gh run list/view).
type RunReader interface {
	ListRuns(ctx context.Context, repo string, opts RunListOptions) ([]Run, error)
	Run(ctx context.Context, repo string, id int64) (*Run, error)
	// RunJobs lists the jobs of a run attempt; attempt 0 means the latest.
	RunJobs(ctx context.Context, repo string, runID int64, attempt int) ([]Job, error)
	// JobLog returns at most maxBytes of a job's log and whether the log was
	// truncated. Implementations fetch logs only through host-configured
	// endpoints.
	JobLog(ctx context.Context, repo string, jobID int64, maxBytes int64) ([]byte, bool, error)
	// Workflows lists the repository's workflows, for --workflow lookups.
	Workflows(ctx context.Context, repo string) ([]Workflow, error)
}

// RunListOptions filters ListRuns. Workflow is a workflow ID, file name or
// name already resolved by the caller to WorkflowID when nonzero.
type RunListOptions struct {
	Branch     string
	WorkflowID int64
	Status     string
	Event      string
	User       string
	Commit     string
	Limit      int
}

// Run is a workflow run.
type Run struct {
	ID           int64     `json:"databaseId"`
	Name         string    `json:"name"`
	DisplayTitle string    `json:"displayTitle"`
	HeadBranch   string    `json:"headBranch"`
	HeadSHA      string    `json:"headSha"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
	StartedAt    time.Time `json:"startedAt"`
	Attempt      int       `json:"attempt"`
	Status       string    `json:"status"`
	Conclusion   string    `json:"conclusion"`
	Event        string    `json:"event"`
	Number       int64     `json:"number"`
	WorkflowID   int64     `json:"workflowDatabaseId"`
	WorkflowName string    `json:"workflowName"`
	URL          string    `json:"url"`
	// HeadCommitMessage backs the display title when DisplayTitle is empty.
	HeadCommitMessage string `json:"-"`
	Jobs              []Job  `json:"-"`
}

// Job is a workflow job.
type Job struct {
	ID          int64     `json:"databaseId"`
	Name        string    `json:"name"`
	Status      string    `json:"status"`
	Conclusion  string    `json:"conclusion"`
	StartedAt   time.Time `json:"startedAt"`
	CompletedAt time.Time `json:"completedAt"`
	URL         string    `json:"url"`
	RunID       int64     `json:"-"`
	Steps       []Step    `json:"steps"`
}

// Step is a job step.
type Step struct {
	Name        string    `json:"name"`
	Status      string    `json:"status"`
	Conclusion  string    `json:"conclusion"`
	Number      int       `json:"number"`
	StartedAt   time.Time `json:"startedAt"`
	CompletedAt time.Time `json:"completedAt"`
}

// Workflow is an Actions workflow.
type Workflow struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Path  string `json:"path"`
	State string `json:"state"`
}
