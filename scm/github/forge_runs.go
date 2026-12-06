package github

// Request shapes follow GitHub CLI v2.106.1 (MIT License, Copyright (c)
// 2019 GitHub Inc., github.com/cli/cli pkg/cmd/run/shared and
// pkg/cmd/workflow/shared): the same endpoints, query parameters, page sizes
// and the PullRequestForRun GraphQL query.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/Suhaibinator/AgentFS/internal/ratelimit"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/internal/rest"
)

// Owner: group G4 (runs). Logs redirect to a separate storage origin; they
// are downloaded only when the host enables them with WithActionsLogs, with
// a host-supplied client that never carries the API credentials.

type restRun struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	DisplayTitle string `json:"display_title"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
	StartedAt    string `json:"run_started_at"`
	Status       string `json:"status"`
	Conclusion   string `json:"conclusion"`
	Event        string `json:"event"`
	WorkflowID   int64  `json:"workflow_id"`
	RunNumber    int64  `json:"run_number"`
	RunAttempt   int    `json:"run_attempt"`
	HeadBranch   string `json:"head_branch"`
	HeadSHA      string `json:"head_sha"`
	HTMLURL      string `json:"html_url"`
	HeadCommit   *struct {
		Message string `json:"message"`
	} `json:"head_commit"`
	HeadRepository *struct {
		Name  string `json:"name"`
		Owner struct {
			Login string `json:"login"`
		} `json:"owner"`
	} `json:"head_repository"`
}

func timeValue(value string) time.Time {
	if t := apiTime(value); t != nil {
		return *t
	}
	return time.Time{}
}

func (r restRun) run() scm.Run {
	out := scm.Run{
		ID: r.ID, Name: r.Name, DisplayTitle: r.DisplayTitle, HeadBranch: r.HeadBranch, HeadSHA: r.HeadSHA,
		CreatedAt: timeValue(r.CreatedAt), UpdatedAt: timeValue(r.UpdatedAt), StartedAt: timeValue(r.StartedAt),
		Attempt: r.RunAttempt, Status: r.Status, Conclusion: r.Conclusion, Event: r.Event, Number: r.RunNumber,
		WorkflowID: r.WorkflowID, URL: r.HTMLURL,
	}
	if r.HeadCommit != nil {
		out.HeadCommitMessage = r.HeadCommit.Message
	}
	if r.HeadRepository != nil && r.HeadRepository.Owner.Login != "" {
		out.HeadRepository = r.HeadRepository.Owner.Login + "/" + r.HeadRepository.Name
	}
	return out
}

type restJob struct {
	ID          int64  `json:"id"`
	RunID       int64  `json:"run_id"`
	Status      string `json:"status"`
	Conclusion  string `json:"conclusion"`
	Name        string `json:"name"`
	StartedAt   string `json:"started_at"`
	CompletedAt string `json:"completed_at"`
	HTMLURL     string `json:"html_url"`
	Steps       []struct {
		Name        string `json:"name"`
		Status      string `json:"status"`
		Conclusion  string `json:"conclusion"`
		Number      int    `json:"number"`
		StartedAt   string `json:"started_at"`
		CompletedAt string `json:"completed_at"`
	} `json:"steps"`
}

func (j restJob) job() scm.Job {
	out := scm.Job{
		ID: j.ID, RunID: j.RunID, Status: j.Status, Conclusion: j.Conclusion, Name: j.Name,
		StartedAt: timeValue(j.StartedAt), CompletedAt: timeValue(j.CompletedAt), URL: j.HTMLURL,
		Steps: make([]scm.Step, 0, len(j.Steps)),
	}
	for _, s := range j.Steps {
		out.Steps = append(out.Steps, scm.Step{
			Name: s.Name, Status: s.Status, Conclusion: s.Conclusion, Number: s.Number,
			StartedAt: timeValue(s.StartedAt), CompletedAt: timeValue(s.CompletedAt),
		})
	}
	return out
}

func actionsPath(repo string, elems ...any) (string, error) {
	endpoint, err := repoPath(repo)
	if err != nil {
		return "", err
	}
	for _, e := range elems {
		switch v := e.(type) {
		case int64:
			if v <= 0 {
				return "", fmt.Errorf("invalid ID %d: %w", v, fs.ErrInvalid)
			}
			endpoint += "/" + strconv.FormatInt(v, 10)
		case int:
			if v <= 0 {
				return "", fmt.Errorf("invalid number %d: %w", v, fs.ErrInvalid)
			}
			endpoint += "/" + strconv.Itoa(v)
		case string:
			endpoint += "/" + url.PathEscape(v)
		}
	}
	return endpoint, nil
}

// ListRuns implements scm.RunReader.
func (p *Provider) ListRuns(ctx context.Context, repo string, opts scm.RunListOptions) ([]scm.Run, error) {
	endpoint, err := actionsPath(repo, "actions", "runs")
	if opts.WorkflowID > 0 {
		endpoint, err = actionsPath(repo, "actions", "workflows", opts.WorkflowID, "runs")
	}
	if err != nil {
		return nil, err
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 20
	}
	query := url.Values{"per_page": {strconv.Itoa(min(limit, 100))}, "exclude_pull_requests": {"true"}}
	for key, value := range map[string]string{
		"branch": opts.Branch, "actor": opts.User, "status": opts.Status, "event": opts.Event,
		"created": opts.Created, "head_sha": opts.Commit,
	} {
		if value != "" {
			query.Set(key, value)
		}
	}
	runs := []scm.Run{}
	for page := 1; ; page++ {
		if page > 1 {
			query.Set("page", strconv.Itoa(page))
		}
		var batch struct {
			WorkflowRuns []restRun `json:"workflow_runs"`
		}
		header, err := p.api(ctx, http.MethodGet, endpoint, query, nil, &batch)
		if err != nil {
			return nil, err
		}
		for _, r := range batch.WorkflowRuns {
			runs = append(runs, r.run())
			if len(runs) == limit {
				return runs, nil
			}
		}
		if !hasNext(header) || len(batch.WorkflowRuns) == 0 {
			return runs, nil
		}
	}
}

// Run implements scm.RunReader.
func (p *Provider) Run(ctx context.Context, repo string, id int64, attempt int) (*scm.Run, error) {
	elems := []any{"actions", "runs", id}
	if attempt > 0 {
		elems = append(elems, "attempts", attempt)
	}
	endpoint, err := actionsPath(repo, elems...)
	if err != nil {
		return nil, err
	}
	var result restRun
	if _, err := p.api(ctx, http.MethodGet, endpoint, url.Values{"exclude_pull_requests": {"true"}}, nil, &result); err != nil {
		return nil, err
	}
	run := result.run()
	if attempt > 0 {
		if run.URL, err = url.JoinPath(run.URL, fmt.Sprintf("/attempts/%d", attempt)); err != nil {
			return nil, err
		}
	}
	return &run, nil
}

// RunJobs implements scm.RunReader.
func (p *Provider) RunJobs(ctx context.Context, repo string, runID int64, attempt int) ([]scm.Job, error) {
	elems := []any{"actions", "runs", runID}
	if attempt > 0 {
		elems = append(elems, "attempts", attempt)
	}
	endpoint, err := actionsPath(repo, append(elems, "jobs")...)
	if err != nil {
		return nil, err
	}
	query := url.Values{"per_page": {"100"}}
	jobs := []scm.Job{}
	for page := 1; ; page++ {
		if page > 1 {
			query.Set("page", strconv.Itoa(page))
		}
		var batch struct {
			Jobs []restJob `json:"jobs"`
		}
		header, err := p.api(ctx, http.MethodGet, endpoint, query, nil, &batch)
		if err != nil {
			return nil, err
		}
		for _, j := range batch.Jobs {
			jobs = append(jobs, j.job())
		}
		if !hasNext(header) || len(batch.Jobs) == 0 {
			return jobs, nil
		}
	}
}

// Job implements scm.RunReader.
func (p *Provider) Job(ctx context.Context, repo string, jobID int64) (*scm.Job, error) {
	endpoint, err := actionsPath(repo, "actions", "jobs", jobID)
	if err != nil {
		return nil, err
	}
	var result restJob
	if _, err := p.api(ctx, http.MethodGet, endpoint, nil, nil, &result); err != nil {
		return nil, err
	}
	job := result.job()
	return &job, nil
}

// Workflows implements scm.RunReader. Pages are read until one is short, as
// gh's GetWorkflows does.
func (p *Provider) Workflows(ctx context.Context, repo string) ([]scm.Workflow, error) {
	endpoint, err := actionsPath(repo, "actions", "workflows")
	if err != nil {
		return nil, err
	}
	workflows := []scm.Workflow{}
	for page := 1; ; page++ {
		var batch struct {
			Workflows []scm.Workflow `json:"workflows"`
		}
		query := url.Values{"per_page": {"100"}, "page": {strconv.Itoa(page)}}
		if _, err := p.api(ctx, http.MethodGet, endpoint, query, nil, &batch); err != nil {
			return nil, err
		}
		workflows = append(workflows, batch.Workflows...)
		if len(batch.Workflows) < 100 {
			return workflows, nil
		}
	}
}

// Workflow implements scm.RunReader.
func (p *Provider) Workflow(ctx context.Context, repo, selector string) (*scm.Workflow, error) {
	name := path.Base(selector)
	if selector == "" || name == "." || name == ".." || strings.ContainsAny(name, "\\\x00") {
		return nil, fmt.Errorf("invalid workflow %q: %w", selector, fs.ErrInvalid)
	}
	endpoint, err := actionsPath(repo, "actions", "workflows", name)
	if err != nil {
		return nil, err
	}
	var workflow scm.Workflow
	if _, err := p.api(ctx, http.MethodGet, endpoint, nil, nil, &workflow); err != nil {
		return nil, err
	}
	return &workflow, nil
}

// RunArtifacts implements scm.RunReader.
func (p *Provider) RunArtifacts(ctx context.Context, repo string, runID int64) ([]scm.Artifact, error) {
	endpoint, err := actionsPath(repo, "actions", "runs", runID, "artifacts")
	if err != nil {
		return nil, err
	}
	query := url.Values{"per_page": {"100"}}
	var artifacts []scm.Artifact
	for page := 1; ; page++ {
		if page > 1 {
			query.Set("page", strconv.Itoa(page))
		}
		var batch struct {
			Artifacts []struct {
				Name    string `json:"name"`
				Size    int64  `json:"size_in_bytes"`
				Expired bool   `json:"expired"`
			} `json:"artifacts"`
		}
		header, err := p.api(ctx, http.MethodGet, endpoint, query, nil, &batch)
		if err != nil {
			return nil, err
		}
		for _, a := range batch.Artifacts {
			artifacts = append(artifacts, scm.Artifact{Name: a.Name, SizeInBytes: a.Size, Expired: a.Expired})
		}
		if !hasNext(header) || len(batch.Artifacts) == 0 {
			return artifacts, nil
		}
	}
}

// JobAnnotations implements scm.RunReader. A job's check run shares its ID.
func (p *Provider) JobAnnotations(ctx context.Context, repo string, jobID int64) ([]scm.Annotation, error) {
	endpoint, err := actionsPath(repo, "check-runs", jobID, "annotations")
	if err != nil {
		return nil, err
	}
	var result []struct {
		Path      string `json:"path"`
		StartLine int    `json:"start_line"`
		Level     string `json:"annotation_level"`
		Message   string `json:"message"`
	}
	if _, err := p.api(ctx, http.MethodGet, endpoint, nil, nil, &result); err != nil {
		return nil, err
	}
	annotations := make([]scm.Annotation, 0, len(result))
	for _, a := range result {
		annotations = append(annotations, scm.Annotation{Path: a.Path, StartLine: a.StartLine, Level: a.Level, Message: a.Message})
	}
	return annotations, nil
}

// PullRequestForRun implements scm.RunReader with gh's query.
func (p *Provider) PullRequestForRun(ctx context.Context, repo string, run scm.Run) (int, error) {
	owner, name, err := splitRepo(repo)
	if err != nil {
		return 0, err
	}
	const query = `
		query PullRequestForRun($owner: String!, $repo: String!, $headRefName: String!) {
			repository(owner: $owner, name: $repo) {
				pullRequests(headRefName: $headRefName, first: 1, orderBy: { field: CREATED_AT, direction: DESC }) {
					nodes {
						number
						headRepository {
							owner {
								login
							}
							name
						}
					}
				}
			}
		}`
	var resp struct {
		Repository struct {
			PullRequests struct {
				Nodes []struct {
					Number         int
					HeadRepository *struct {
						Owner struct{ Login string }
						Name  string
					}
				}
			}
		}
	}
	variables := map[string]any{"owner": owner, "repo": name, "headRefName": run.HeadBranch}
	if err := p.graphQL(ctx, strings.TrimSpace(query), variables, &resp); err != nil {
		return 0, err
	}
	for _, pr := range resp.Repository.PullRequests.Nodes {
		if pr.HeadRepository != nil && strings.EqualFold(pr.HeadRepository.Owner.Login+"/"+pr.HeadRepository.Name, run.HeadRepository) {
			return pr.Number, nil
		}
	}
	return 0, fmt.Errorf("no matching PR found for %s", run.HeadBranch)
}

// LogConfig enables GitHub Actions log downloads. GitHub answers a log
// request with a redirect to a short-lived signed URL on a storage origin;
// the download goes there with DownloadClient and never with the API
// credentials.
type LogConfig struct {
	// RedirectOrigins are the trusted HTTPS origins for log downloads, such
	// as "https://results.example.com". A leading "*." matches subdomains:
	// "https://*.blob.core.windows.net". The API origin is always trusted.
	// When empty for api.github.com, GitHub's Actions log origins
	// (*.actions.githubusercontent.com and *.blob.core.windows.net) are used.
	RedirectOrigins []string
	// DownloadClient supplies the transport and timeout for downloads. Use
	// an unauthenticated transport. Cookies and redirects are disabled. A
	// rate-limited download is retried with a fresh redirect from the API,
	// because the signed URL expires after a minute.
	DownloadClient *http.Client
}

type logDownloads struct {
	client  *http.Client
	origins []string
}

// WithActionsLogs enables gh run view --log and --log-failed. Without it
// those commands report that logs are unavailable.
func (p *Provider) WithActionsLogs(config LogConfig) error {
	api, err := p.client.Endpoint("/")
	if err != nil || archiveOrigin(api) == "" {
		return errors.New("GitHub Actions logs require an HTTPS API URL")
	}
	origins := config.RedirectOrigins
	if len(origins) == 0 && archiveOrigin(api) == "api.github.com" {
		origins = []string{"https://*.actions.githubusercontent.com", "https://*.blob.core.windows.net"}
	}
	var normalized []string
	for _, origin := range origins {
		wildcard := strings.Contains(origin, "://*.")
		u, err := url.Parse(strings.Replace(origin, "://*.", "://", 1))
		if err != nil || archiveOrigin(u) == "" || (u.EscapedPath() != "" && u.EscapedPath() != "/") ||
			u.RawQuery != "" || u.ForceQuery || strings.Contains(origin, "#") {
			return fmt.Errorf("invalid GitHub Actions log origin %q", origin)
		}
		host := archiveOrigin(u)
		if wildcard {
			host = "*." + host
		}
		normalized = append(normalized, host)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if config.DownloadClient != nil {
		client.Transport = config.DownloadClient.Transport
		client.Timeout = config.DownloadClient.Timeout
	}
	client = ratelimit.Wrap(client, ratelimit.Options{Policy: ratelimit.Generic, FailFast: true})
	p.forge.mu.Lock()
	p.forge.logs = &logDownloads{client: client, origins: normalized}
	p.forge.mu.Unlock()
	return nil
}

func (c *logDownloads) allows(source, destination *url.URL) bool {
	origin := archiveOrigin(destination)
	if origin == "" || destination.Fragment != "" {
		return false
	}
	if origin == archiveOrigin(source) {
		return true
	}
	for _, allowed := range c.origins {
		if suffix, ok := strings.CutPrefix(allowed, "*"); ok {
			if strings.HasSuffix(origin, suffix) && !strings.Contains(strings.TrimSuffix(origin, suffix), ":") {
				return true
			}
		} else if origin == allowed {
			return true
		}
	}
	return false
}

// errLogsDisabled reports that the host has not enabled log downloads.
var errLogsDisabled = errors.New("GitHub Actions logs are not available: the host has not enabled log downloads for this GitHub provider")

// fetchLog reads at most maxBytes of a log endpoint, following one redirect
// to a trusted storage origin with the download client. A rate-limited
// download asks the API for a fresh redirect after the wait.
func (p *Provider) fetchLog(ctx context.Context, endpoint string, maxBytes int64) ([]byte, bool, error) {
	var data []byte
	var truncated bool
	err := ratelimit.Retry(ctx, func() error {
		var err error
		data, truncated, err = p.fetchLogOnce(ctx, endpoint, maxBytes)
		return err
	})
	return data, truncated, err
}

func (p *Provider) fetchLogOnce(ctx context.Context, endpoint string, maxBytes int64) ([]byte, bool, error) {
	raw, err := p.client.Get(ctx, endpoint, nil, nil, maxBytes)
	if err != nil {
		return nil, false, err
	}
	switch raw.StatusCode {
	case http.StatusOK:
		return raw.Body, raw.Truncated, nil
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		return nil, false, p.statusError(endpoint, raw)
	}
	p.forge.mu.Lock()
	config := p.forge.logs
	p.forge.mu.Unlock()
	if config == nil {
		return nil, false, errLogsDisabled
	}
	source, err := p.client.Endpoint(endpoint)
	if err != nil {
		return nil, false, err
	}
	location := raw.Header.Get("Location")
	destination, err := source.Parse(location)
	if location == "" || err != nil || !config.allows(source, destination) {
		return nil, false, errors.New("GitHub redirected the log download outside the trusted origins")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, destination.String(), nil)
	if err != nil {
		return nil, false, errors.New("could not create GitHub Actions log request")
	}
	req.Header.Set("Accept-Encoding", "identity")
	response, err := config.client.Do(req)
	if err != nil {
		if limit, ok := ratelimit.AsError(err); ok {
			return nil, false, limit
		}
		// The signed URL is a credential; never include it in errors.
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		return nil, false, errors.New("GitHub Actions log download failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, false, fmt.Errorf("GitHub Actions log download returned HTTP %d", response.StatusCode)
	}
	body, err := rest.ReadRaw(ctx, response, maxBytes)
	if err != nil {
		return nil, false, err
	}
	return body.Body, body.Truncated, nil
}

// statusError formats a non-success raw response like p.api's errors.
func (p *Provider) statusError(endpoint string, raw *rest.RawResponse) error {
	target := endpoint
	if u, err := p.client.Endpoint(endpoint); err == nil {
		u.User, u.RawQuery, u.Fragment = nil, "", ""
		target = u.String()
	}
	var parsed struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw.Body, &parsed)
	message := parsed.Message
	if message == "" {
		message = http.StatusText(raw.StatusCode)
	}
	return &scm.HTTPError{StatusCode: raw.StatusCode, Message: message, URL: target}
}

// RunLog implements scm.RunReader.
func (p *Provider) RunLog(ctx context.Context, repo string, runID int64, attempt int, maxBytes int64) ([]byte, error) {
	elems := []any{"actions", "runs", runID}
	if attempt > 0 {
		elems = append(elems, "attempts", attempt)
	}
	endpoint, err := actionsPath(repo, append(elems, "logs")...)
	if err != nil {
		return nil, err
	}
	data, truncated, err := p.fetchLog(ctx, endpoint, maxBytes)
	if err != nil {
		return nil, err
	}
	if truncated {
		return nil, scm.ErrLogTooLarge
	}
	return data, nil
}

// JobLog implements scm.RunReader.
func (p *Provider) JobLog(ctx context.Context, repo string, jobID int64, maxBytes int64) ([]byte, bool, error) {
	endpoint, err := actionsPath(repo, "actions", "jobs", jobID, "logs")
	if err != nil {
		return nil, false, err
	}
	return p.fetchLog(ctx, endpoint, maxBytes)
}
