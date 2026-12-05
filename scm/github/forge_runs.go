package github

import (
	"context"

	"github.com/Suhaibinator/AgentFS/scm"
)

// Owner: group G4 (runs). Replace each stub with an implementation. Job logs
// redirect to a separate storage host: follow the archive download pattern in
// archive.go (a host-configured download client and redirect origin) rather
// than sending API credentials to the redirect target.

// ListRuns implements scm.RunReader.
func (p *Provider) ListRuns(ctx context.Context, repo string, opts scm.RunListOptions) ([]scm.Run, error) {
	return nil, notImplemented("workflow run list")
}

// Run implements scm.RunReader.
func (p *Provider) Run(ctx context.Context, repo string, id int64) (*scm.Run, error) {
	return nil, notImplemented("workflow run view")
}

// RunJobs implements scm.RunReader.
func (p *Provider) RunJobs(ctx context.Context, repo string, runID int64, attempt int) ([]scm.Job, error) {
	return nil, notImplemented("workflow run jobs")
}

// JobLog implements scm.RunReader.
func (p *Provider) JobLog(ctx context.Context, repo string, jobID int64, maxBytes int64) ([]byte, bool, error) {
	return nil, false, notImplemented("workflow job log")
}

// Workflows implements scm.RunReader.
func (p *Provider) Workflows(ctx context.Context, repo string) ([]scm.Workflow, error) {
	return nil, notImplemented("workflow list")
}
