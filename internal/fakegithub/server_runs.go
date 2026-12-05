package fakegithub

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Owner: group G4 (runs). Actions handlers. Logs are served the way GitHub
// serves them: the API answers with a redirect to a signed URL on a separate
// storage origin (LogHost), which only LogClient's transport serves. That
// transport fails the test if a request carries credentials.

// LogHost is the fake Actions log storage origin.
const LogHost = "results-receiver.actions.fake.test"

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
	// HeadCommitMessage backs the title when DisplayTitle is empty.
	HeadCommitMessage string
	// HeadRepo is the head repository "owner/name"; empty means this
	// repository.
	HeadRepo  string
	Artifacts []Artifact
	// NoLogs makes the run's log archive answer 404.
	NoLogs bool
	// Archive, when set, is served as the log archive (file name to
	// content) instead of one built from the jobs.
	Archive map[string]string
	// URL overrides html_url.
	URL string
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
	// Attempt is the run attempt the job belongs to; zero means the latest.
	Attempt int
	// StepLogs are per-step logs in the run's log archive, by step number.
	StepLogs map[int]string
	// OmitFromArchive leaves the job out of the run's log archive, so gh
	// fetches its log from the job log endpoint.
	OmitFromArchive bool
	Annotations     []Annotation
	// AnnotationsForbidden makes the annotations endpoint answer 403.
	AnnotationsForbidden bool
	// URL overrides html_url.
	URL string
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

// Artifact is a run artifact.
type Artifact struct {
	Name    string
	Size    int64
	Expired bool
}

// Annotation is a check run annotation.
type Annotation struct {
	Path      string
	StartLine int
	Level     string
	Message   string
}

func init() {
	HandleREST("GET /repos/{owner}/{repo}/actions/runs", func(s *Server, w http.ResponseWriter, r *http.Request) {
		if repo := s.repoFromPath(w, r); repo != nil {
			s.serveRuns(w, r, repo, 0)
		}
	})
	HandleREST("GET /repos/{owner}/{repo}/actions/workflows/{id}/runs", func(s *Server, w http.ResponseWriter, r *http.Request) {
		repo := s.repoFromPath(w, r)
		if repo == nil {
			return
		}
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || findWorkflow(repo, r.PathValue("id")) == nil {
			NotFound(w)
			return
		}
		s.serveRuns(w, r, repo, id)
	})
	HandleREST("GET /repos/{owner}/{repo}/actions/runs/{id}", func(s *Server, w http.ResponseWriter, r *http.Request) {
		if repo, run := s.runFromPath(w, r); run != nil {
			writeJSON(w, http.StatusOK, s.RunREST(repo, run, 0))
		}
	})
	HandleREST("GET /repos/{owner}/{repo}/actions/runs/{id}/attempts/{attempt}", func(s *Server, w http.ResponseWriter, r *http.Request) {
		if repo, run, attempt := s.attemptFromPath(w, r); run != nil {
			writeJSON(w, http.StatusOK, s.RunREST(repo, run, attempt))
		}
	})
	HandleREST("GET /repos/{owner}/{repo}/actions/runs/{id}/jobs", func(s *Server, w http.ResponseWriter, r *http.Request) {
		if repo, run := s.runFromPath(w, r); run != nil {
			s.serveJobs(w, r, repo, run, 0)
		}
	})
	HandleREST("GET /repos/{owner}/{repo}/actions/runs/{id}/attempts/{attempt}/jobs", func(s *Server, w http.ResponseWriter, r *http.Request) {
		if repo, run, attempt := s.attemptFromPath(w, r); run != nil {
			s.serveJobs(w, r, repo, run, attempt)
		}
	})
	HandleREST("GET /repos/{owner}/{repo}/actions/jobs/{id}", func(s *Server, w http.ResponseWriter, r *http.Request) {
		if repo, run, job := s.jobFromPath(w, r); job != nil {
			writeJSON(w, http.StatusOK, s.JobREST(repo, run, job))
		}
	})
	HandleREST("GET /repos/{owner}/{repo}/actions/jobs/{id}/logs", func(s *Server, w http.ResponseWriter, r *http.Request) {
		if repo, _, job := s.jobFromPath(w, r); job != nil {
			s.redirectToLog(w, fmt.Sprintf("/jobs/%d/%d.txt", repo.ID, job.ID))
		}
	})
	HandleREST("GET /repos/{owner}/{repo}/actions/runs/{id}/logs", func(s *Server, w http.ResponseWriter, r *http.Request) {
		if repo, run := s.runFromPath(w, r); run != nil {
			s.redirectToArchive(w, repo, run, latestAttempt(run))
		}
	})
	HandleREST("GET /repos/{owner}/{repo}/actions/runs/{id}/attempts/{attempt}/logs", func(s *Server, w http.ResponseWriter, r *http.Request) {
		if repo, run, attempt := s.attemptFromPath(w, r); run != nil {
			s.redirectToArchive(w, repo, run, attempt)
		}
	})
	HandleREST("GET /repos/{owner}/{repo}/actions/runs/{id}/artifacts", func(s *Server, w http.ResponseWriter, r *http.Request) {
		_, run := s.runFromPath(w, r)
		if run == nil {
			return
		}
		items := make([]any, 0, len(run.Artifacts))
		for _, a := range run.Artifacts {
			items = append(items, map[string]any{"name": a.Name, "size_in_bytes": a.Size, "expired": a.Expired})
		}
		paginateObject(w, r, "artifacts", items)
	})
	HandleREST("GET /repos/{owner}/{repo}/actions/workflows", func(s *Server, w http.ResponseWriter, r *http.Request) {
		repo := s.repoFromPath(w, r)
		if repo == nil {
			return
		}
		items := make([]any, 0, len(repo.Workflows))
		for _, wf := range repo.Workflows {
			items = append(items, workflowREST(wf))
		}
		paginateObject(w, r, "workflows", items)
	})
	HandleREST("GET /repos/{owner}/{repo}/actions/workflows/{id}", func(s *Server, w http.ResponseWriter, r *http.Request) {
		repo := s.repoFromPath(w, r)
		if repo == nil {
			return
		}
		wf := findWorkflow(repo, r.PathValue("id"))
		if wf == nil {
			NotFound(w)
			return
		}
		writeJSON(w, http.StatusOK, workflowREST(wf))
	})
	HandleREST("GET /repos/{owner}/{repo}/check-runs/{id}/annotations", func(s *Server, w http.ResponseWriter, r *http.Request) {
		_, _, job := s.jobFromPath(w, r)
		if job == nil {
			return
		}
		if job.AnnotationsForbidden {
			writeJSON(w, http.StatusForbidden, map[string]string{"message": "Resource not accessible by integration"})
			return
		}
		out := make([]map[string]any, 0, len(job.Annotations))
		for _, a := range job.Annotations {
			out = append(out, map[string]any{"path": a.Path, "start_line": a.StartLine, "annotation_level": a.Level, "message": a.Message})
		}
		writeJSON(w, http.StatusOK, out)
	})
	HandleGraphQL("PullRequestForRun", func(s *Server, _ string, variables map[string]any) (any, error) {
		repo, err := s.RepoFromVariables(variables)
		if err != nil {
			return nil, err
		}
		head, _ := variables["headRefName"].(string)
		var pulls []*Pull
		for _, p := range repo.Pulls {
			if p.Head == head {
				pulls = append(pulls, p)
			}
		}
		slices.SortFunc(pulls, func(a, b *Pull) int {
			if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
				return c
			}
			return b.Number - a.Number
		})
		nodes := []any{}
		for _, p := range pulls[:min(1, len(pulls))] {
			owner, name := p.HeadOwner, p.HeadRepo
			if owner == "" {
				owner, name = repo.Owner, repo.Name
			}
			nodes = append(nodes, map[string]any{"number": p.Number, "headRepository": map[string]any{"owner": map[string]any{"login": owner}, "name": name}})
		}
		return map[string]any{"repository": map[string]any{"pullRequests": map[string]any{"nodes": nodes}}}, nil
	})
}

// AddWorkflow adds an active workflow.
func (r *Repo) AddWorkflow(id int64, name, file string) *Workflow {
	wf := &Workflow{ID: id, Name: name, Path: ".github/workflows/" + file, State: "active"}
	r.Workflows = append(r.Workflows, wf)
	return wf
}

// AddRun adds a run; list endpoints return runs in the order added.
func (r *Repo) AddRun(run *Run) *Run {
	r.Runs = append(r.Runs, run)
	return run
}

func latestAttempt(run *Run) int { return max(run.Attempt, 1) }

func jobAttempt(run *Run, job *Job) int {
	if job.Attempt > 0 {
		return job.Attempt
	}
	return latestAttempt(run)
}

func findRun(repo *Repo, id string) *Run {
	for _, run := range repo.Runs {
		if strconv.FormatInt(run.ID, 10) == id {
			return run
		}
	}
	return nil
}

func findWorkflow(repo *Repo, selector string) *Workflow {
	for _, wf := range repo.Workflows {
		if strconv.FormatInt(wf.ID, 10) == selector || path.Base(wf.Path) == selector {
			return wf
		}
	}
	return nil
}

func (s *Server) runFromPath(w http.ResponseWriter, r *http.Request) (*Repo, *Run) {
	repo := s.repoFromPath(w, r)
	if repo == nil {
		return nil, nil
	}
	run := findRun(repo, r.PathValue("id"))
	if run == nil {
		NotFound(w)
	}
	return repo, run
}

func (s *Server) attemptFromPath(w http.ResponseWriter, r *http.Request) (*Repo, *Run, int) {
	repo, run := s.runFromPath(w, r)
	if run == nil {
		return nil, nil, 0
	}
	attempt, err := strconv.Atoi(r.PathValue("attempt"))
	if err != nil || attempt < 1 || attempt > latestAttempt(run) {
		NotFound(w)
		return nil, nil, 0
	}
	return repo, run, attempt
}

func (s *Server) jobFromPath(w http.ResponseWriter, r *http.Request) (*Repo, *Run, *Job) {
	repo := s.repoFromPath(w, r)
	if repo == nil {
		return nil, nil, nil
	}
	for _, run := range repo.Runs {
		for _, job := range run.Jobs {
			if strconv.FormatInt(job.ID, 10) == r.PathValue("id") {
				return repo, run, job
			}
		}
	}
	NotFound(w)
	return nil, nil, nil
}

func (s *Server) serveRuns(w http.ResponseWriter, r *http.Request, repo *Repo, workflowID int64) {
	q := r.URL.Query()
	items := []any{}
	for _, run := range repo.Runs {
		switch {
		case workflowID != 0 && run.WorkflowID != workflowID,
			q.Get("branch") != "" && run.HeadBranch != q.Get("branch"),
			q.Get("actor") != "" && !strings.EqualFold(run.Actor, q.Get("actor")),
			q.Get("event") != "" && run.Event != q.Get("event"),
			q.Get("head_sha") != "" && run.HeadSHA != q.Get("head_sha"),
			q.Get("status") != "" && run.Status != q.Get("status") && run.Conclusion != q.Get("status"),
			q.Get("created") != "" && !createdMatches(run.CreatedAt, q.Get("created")):
			continue
		}
		items = append(items, s.RunREST(repo, run, 0))
	}
	paginateObject(w, r, "workflow_runs", items)
}

// createdMatches supports GitHub's ">=DATE", "<=DATE" and "DATE" filters.
func createdMatches(at time.Time, filter string) bool {
	op, date := "", filter
	for _, prefix := range []string{">=", "<=", ">", "<"} {
		if rest, ok := strings.CutPrefix(filter, prefix); ok {
			op, date = prefix, rest
			break
		}
	}
	day, err := time.Parse("2006-01-02", date)
	if err != nil {
		return false
	}
	at = at.UTC().Truncate(24 * time.Hour)
	switch op {
	case ">=":
		return !at.Before(day)
	case "<=":
		return !at.After(day)
	case ">":
		return at.After(day)
	case "<":
		return at.Before(day)
	}
	return at.Equal(day)
}

func (s *Server) serveJobs(w http.ResponseWriter, r *http.Request, repo *Repo, run *Run, attempt int) {
	if attempt == 0 {
		attempt = latestAttempt(run)
	}
	items := []any{}
	for _, job := range run.Jobs {
		if jobAttempt(run, job) == attempt {
			items = append(items, s.JobREST(repo, run, job))
		}
	}
	paginateObject(w, r, "jobs", items)
}

// RunREST renders a run as the REST API does. A nonzero attempt renders
// that attempt.
func (s *Server) RunREST(repo *Repo, run *Run, attempt int) map[string]any {
	if attempt == 0 {
		attempt = latestAttempt(run)
	}
	headOwner, headName := repo.Owner, repo.Name
	if run.HeadRepo != "" {
		headOwner, headName, _ = strings.Cut(run.HeadRepo, "/")
	}
	var conclusion any
	if run.Conclusion != "" {
		conclusion = run.Conclusion
	}
	var started any
	if !run.StartedAt.IsZero() {
		started = Time(run.StartedAt)
	}
	htmlURL := run.URL
	if htmlURL == "" {
		htmlURL = s.WebURL(fmt.Sprintf("%s/actions/runs/%d", repo.FullName(), run.ID))
	}
	return map[string]any{
		"id": run.ID, "name": run.Name, "display_title": run.DisplayTitle,
		"created_at": Time(run.CreatedAt), "updated_at": Time(run.UpdatedAt), "run_started_at": started,
		"status": run.Status, "conclusion": conclusion, "event": run.Event, "workflow_id": run.WorkflowID,
		"run_number": run.Number, "run_attempt": attempt, "head_branch": run.HeadBranch, "head_sha": run.HeadSHA,
		"html_url":    htmlURL,
		"jobs_url":    s.APIURLFor(fmt.Sprintf("repos/%s/actions/runs/%d/jobs", repo.FullName(), run.ID)),
		"actor":       map[string]any{"login": run.Actor},
		"head_commit": map[string]any{"message": run.HeadCommitMessage},
		"head_repository": map[string]any{
			"name": headName, "full_name": headOwner + "/" + headName, "owner": map[string]any{"login": headOwner},
		},
	}
}

// JobREST renders a job as the REST API does.
func (s *Server) JobREST(repo *Repo, run *Run, job *Job) map[string]any {
	optional := func(t time.Time) any {
		if t.IsZero() {
			return nil
		}
		return Time(t)
	}
	var conclusion any
	if job.Conclusion != "" {
		conclusion = job.Conclusion
	}
	htmlURL := job.URL
	if htmlURL == "" {
		htmlURL = s.WebURL(fmt.Sprintf("%s/actions/runs/%d/job/%d", repo.FullName(), run.ID, job.ID))
	}
	steps := make([]any, 0, len(job.Steps))
	for _, step := range job.Steps {
		var c any
		if step.Conclusion != "" {
			c = step.Conclusion
		}
		steps = append(steps, map[string]any{
			"name": step.Name, "status": step.Status, "conclusion": c, "number": step.Number,
			"started_at": optional(step.StartedAt), "completed_at": optional(step.CompletedAt),
		})
	}
	return map[string]any{
		"id": job.ID, "run_id": run.ID, "run_attempt": jobAttempt(run, job), "status": job.Status, "conclusion": conclusion,
		"name": job.Name, "started_at": optional(job.StartedAt), "completed_at": optional(job.CompletedAt),
		"html_url": htmlURL,
		"steps":    steps,
	}
}

func workflowREST(wf *Workflow) map[string]any {
	return map[string]any{"id": wf.ID, "name": wf.Name, "path": wf.Path, "state": wf.State}
}

// paginateObject serves items wrapped as {"total_count": n, key: page} with
// GitHub's per_page, page and Link header.
func paginateObject(w http.ResponseWriter, r *http.Request, key string, items []any) {
	perPage, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
	if perPage <= 0 {
		perPage = 30
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page <= 0 {
		page = 1
	}
	start := min((page-1)*perPage, len(items))
	end := min(start+perPage, len(items))
	if end < len(items) {
		next := *r.URL
		query := next.Query()
		query.Set("page", strconv.Itoa(page+1))
		next.RawQuery = query.Encode()
		w.Header().Set("Link", fmt.Sprintf("<https://%s%s>; rel=\"next\"", r.Host, next.RequestURI()))
	}
	writeJSON(w, http.StatusOK, map[string]any{"total_count": len(items), key: items[start:end]})
}

// logSignature is the fake signed-URL credential for a log object.
func logSignature(object string) string {
	return fmt.Sprintf("sv=fake&sig=%x", len(object)*7919)
}

func (s *Server) redirectToLog(w http.ResponseWriter, object string) {
	w.Header().Set("Location", "https://"+LogHost+object+"?"+logSignature(object))
	w.WriteHeader(http.StatusFound)
}

func (s *Server) redirectToArchive(w http.ResponseWriter, repo *Repo, run *Run, attempt int) {
	if run.NoLogs {
		NotFound(w)
		return
	}
	s.redirectToLog(w, fmt.Sprintf("/runs/%d/%d/%d.zip", repo.ID, run.ID, attempt))
}

type logState struct {
	mu       sync.Mutex
	requests []Request
}

var logStates sync.Map // *Server -> *logState

func (s *Server) logState() *logState {
	v, _ := logStates.LoadOrStore(s, &logState{})
	return v.(*logState)
}

// LogClient returns the unauthenticated client a provider should use for
// log downloads (github.LogConfig.DownloadClient). It serves only LogHost.
func (s *Server) LogClient() *http.Client { return &http.Client{Transport: logTransport{s}} }

// LogRequests returns the recorded log storage requests.
func (s *Server) LogRequests() []Request {
	st := s.logState()
	st.mu.Lock()
	defer st.mu.Unlock()
	return append([]Request(nil), st.requests...)
}

type logTransport struct{ s *Server }

func (t logTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	s := t.s
	if req.Body != nil {
		req.Body.Close()
	}
	if req.URL.Scheme != "https" || !strings.EqualFold(req.URL.Host, LogHost) {
		s.t.Errorf("fakegithub: log request to unexpected origin %s://%s", req.URL.Scheme, req.URL.Host)
		return nil, errors.New("fakegithub: unexpected origin")
	}
	if req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
		s.t.Errorf("fakegithub: credentials sent to the log storage origin")
	}
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	recorder := httptest.NewRecorder()
	s.mu.Lock()
	body, ok := s.logObject(req.URL.Path)
	s.mu.Unlock()
	switch {
	case req.URL.RawQuery != logSignature(req.URL.Path):
		recorder.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(recorder, "AuthenticationFailed")
	case !ok:
		recorder.WriteHeader(http.StatusNotFound)
	default:
		recorder.Header().Set("Content-Type", "application/octet-stream")
		_, _ = recorder.Write(body)
	}
	st := s.logState()
	st.mu.Lock()
	st.requests = append(st.requests, Request{Method: req.Method, Host: req.URL.Host, Path: req.URL.Path, Query: req.URL.Query(), Header: req.Header.Clone(), Status: recorder.Code})
	st.mu.Unlock()
	return recorder.Result(), nil
}

// logObject renders a stored log: "/jobs/REPO/JOB.txt" or
// "/runs/REPO/RUN/ATTEMPT.zip". Call with the lock held.
func (s *Server) logObject(p string) ([]byte, bool) {
	parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
	var repo *Repo
	if len(parts) >= 3 {
		for _, r := range s.Repos {
			if strconv.FormatInt(r.ID, 10) == parts[1] {
				repo = r
			}
		}
	}
	if repo == nil {
		return nil, false
	}
	switch {
	case parts[0] == "jobs" && len(parts) == 3:
		for _, run := range repo.Runs {
			for _, job := range run.Jobs {
				if strconv.FormatInt(job.ID, 10)+".txt" == parts[2] {
					return []byte(job.Log), true
				}
			}
		}
	case parts[0] == "runs" && len(parts) == 4:
		run := findRun(repo, parts[2])
		attempt, err := strconv.Atoi(strings.TrimSuffix(parts[3], ".zip"))
		if run == nil || err != nil {
			return nil, false
		}
		return runArchive(run, attempt), true
	}
	return nil, false
}

// LogFileName is the name GitHub gives a job in log archives: without "/"
// and ":".
func LogFileName(job string) string {
	return strings.NewReplacer("/", "", ":", "").Replace(job)
}

// runArchive builds a run attempt's log archive: "N_JOB.txt" for each job
// log and "JOB/N_STEP.txt" for each step log.
func runArchive(run *Run, attempt int) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if run.Archive != nil {
		names := make([]string, 0, len(run.Archive))
		for name := range run.Archive {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			f, _ := zw.Create(name)
			_, _ = io.WriteString(f, run.Archive[name])
		}
		_ = zw.Close()
		return buf.Bytes()
	}
	i := 0
	for _, job := range run.Jobs {
		if jobAttempt(run, job) != attempt || job.OmitFromArchive {
			continue
		}
		name := LogFileName(job.Name)
		if job.Log != "" {
			f, _ := zw.Create(fmt.Sprintf("%d_%s.txt", i, name))
			_, _ = io.WriteString(f, job.Log)
		}
		numbers := make([]int, 0, len(job.StepLogs))
		for n := range job.StepLogs {
			numbers = append(numbers, n)
		}
		slices.Sort(numbers)
		for _, n := range numbers {
			stepName := ""
			for _, step := range job.Steps {
				if step.Number == n {
					stepName = LogFileName(step.Name)
				}
			}
			f, _ := zw.Create(fmt.Sprintf("%s/%d_%s.txt", name, n, stepName))
			_, _ = io.WriteString(f, job.StepLogs[n])
		}
		i++
	}
	_ = zw.Close()
	return buf.Bytes()
}
