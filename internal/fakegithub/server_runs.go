package fakegithub

import "time"

// Owner: group G4 (runs). Register Actions handlers here. Serve job logs
// the way GitHub does (a redirect to a separate storage origin) only if the
// provider is configured with a matching download client.

// Workflow is an Actions workflow.
type Workflow struct {
	ID    int64
	Name  string
	Path  string
	State string
}

// Run is a workflow run.
type Run struct {
	ID           int64
	WorkflowID   int64
	Name         string
	DisplayTitle string
	HeadBranch   string
	HeadSHA      string
	Event        string
	Status       string // queued, in_progress, completed
	Conclusion   string // success, failure, cancelled, ...
	Number       int64
	Attempt      int
	Actor        string
	CreatedAt    time.Time
	UpdatedAt    time.Time
	StartedAt    time.Time
	Jobs         []*Job
}

// Job is a workflow job with its log.
type Job struct {
	ID          int64
	Name        string
	Status      string
	Conclusion  string
	StartedAt   time.Time
	CompletedAt time.Time
	Steps       []Step
	Log         string
}

// Step is a job step.
type Step struct {
	Name        string
	Number      int
	Status      string
	Conclusion  string
	StartedAt   time.Time
	CompletedAt time.Time
}
