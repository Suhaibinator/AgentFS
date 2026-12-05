package scm

import (
	"context"
	"errors"
	"time"
)

// RunReader reads GitHub Actions workflow runs, jobs and logs.
// Owner: group G4 (gh run list/view).
type RunReader interface {
	ListRuns(ctx context.Context, repo string, opts RunListOptions) ([]Run, error)
	// Run returns a run; attempt 0 means the latest attempt. For an earlier
	// attempt the URL names that attempt, as gh shows it.
	Run(ctx context.Context, repo string, id int64, attempt int) (*Run, error)
	// RunJobs lists the jobs of a run attempt; attempt 0 means the latest.
	RunJobs(ctx context.Context, repo string, runID int64, attempt int) ([]Job, error)
	// Job returns one job, including its RunID.
	Job(ctx context.Context, repo string, jobID int64) (*Job, error)
	// RunLog returns a run attempt's log archive (a zip file) when it is at
	// most maxBytes, or ErrLogTooLarge. Logs are fetched only through
	// host-configured endpoints.
	RunLog(ctx context.Context, repo string, runID int64, attempt int, maxBytes int64) ([]byte, error)
	// JobLog returns at most maxBytes of a job's log and whether the log was
	// truncated. Implementations fetch logs only through host-configured
	// endpoints.
	JobLog(ctx context.Context, repo string, jobID int64, maxBytes int64) ([]byte, bool, error)
	// Workflows lists the repository's workflows, for --workflow lookups.
	Workflows(ctx context.Context, repo string) ([]Workflow, error)
	// Workflow returns one workflow by numeric ID or workflow file name
	// (such as "ci.yml"). A missing workflow matches fs.ErrNotExist.
	Workflow(ctx context.Context, repo, selector string) (*Workflow, error)
	// RunArtifacts lists a run's artifacts.
	RunArtifacts(ctx context.Context, repo string, runID int64) ([]Artifact, error)
	// JobAnnotations lists the annotations of a job's check run. A job
	// without a check run matches fs.ErrNotExist, and a credential that may
	// not read checks matches fs.ErrPermission.
	JobAnnotations(ctx context.Context, repo string, jobID int64) ([]Annotation, error)
	// PullRequestForRun returns the number of the most recent pull request
	// whose head is the run's branch in the run's head repository, or an
	// error when there is none.
	PullRequestForRun(ctx context.Context, repo string, run Run) (int, error)
}

// ErrLogTooLarge reports a log archive larger than the caller's limit.
var ErrLogTooLarge = errors.New("log archive exceeds the size limit")

// RunListOptions filters ListRuns. WorkflowID is the workflow selected by
// the caller (see Workflow and Workflows), or zero for all workflows.
type RunListOptions struct {
	Branch     string
	WorkflowID int64
	Status     string
	Event      string
	User       string
	Commit     string
	// Created is GitHub's date filter, such as ">=2023-04-24".
	Created string
	Limit   int
}

// Run is a workflow run. JSON field names follow gh run view --json.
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
	// Jobs is set by callers that fetched the run's jobs (gh run view
	// --json jobs).
	Jobs []Job `json:"jobs"`
	// HeadCommitMessage backs the display title when DisplayTitle is empty.
	HeadCommitMessage string `json:"-"`
	// HeadRepository is the "owner/name" of the run's head repository.
	HeadRepository string `json:"-"`
}

// StartedTime is when the run started, or its creation time.
func (r *Run) StartedTime() time.Time {
	if r.StartedAt.IsZero() {
		return r.CreatedAt
	}
	return r.StartedAt
}

// Job is a workflow job. Fields are in JSON name order so nested exports
// match gh's sorted keys.
type Job struct {
	CompletedAt time.Time `json:"completedAt"`
	Conclusion  string    `json:"conclusion"`
	ID          int64     `json:"databaseId"`
	Name        string    `json:"name"`
	StartedAt   time.Time `json:"startedAt"`
	Status      string    `json:"status"`
	Steps       []Step    `json:"steps"`
	URL         string    `json:"url"`
	RunID       int64     `json:"-"`
}

// Step is a job step, with fields in JSON name order.
type Step struct {
	CompletedAt time.Time `json:"completedAt"`
	Conclusion  string    `json:"conclusion"`
	Name        string    `json:"name"`
	Number      int       `json:"number"`
	StartedAt   time.Time `json:"startedAt"`
	Status      string    `json:"status"`
}

// Workflow is an Actions workflow.
type Workflow struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Path  string `json:"path"`
	State string `json:"state"`
}

// Artifact is a workflow run artifact.
type Artifact struct {
	Name        string `json:"name"`
	SizeInBytes int64  `json:"size"`
	Expired     bool   `json:"expired"`
}

// Annotation is a check run annotation.
type Annotation struct {
	Path      string `json:"path"`
	StartLine int    `json:"startLine"`
	// Level is notice, warning or failure.
	Level   string `json:"level"`
	Message string `json:"message"`
}
