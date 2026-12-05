package gh

// Owner: G4 (runs + api). gh run list and gh run view.
//
// Flags, help text, output formats, error messages and the log segment
// selection port GitHub CLI v2.106.1 (MIT License, Copyright (c) 2019 GitHub
// Inc., github.com/cli/cli pkg/cmd/run/list, pkg/cmd/run/view and
// pkg/cmd/run/shared, and pkg/cmd/workflow/shared for --workflow).
// Differences: there is no prompt, so a run or job ID is required; logs are
// read through the provider (scm.RunReader.RunLog and JobLog) with output
// capped at inv.MaxOutput(), and are never cached on the host.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
)

// runFields are the gh --json fields scm.Run exports; run view adds jobs.
var runFields = []string{
	"attempt", "conclusion", "createdAt", "databaseId", "displayTitle", "event", "headBranch",
	"headSha", "name", "number", "startedAt", "status", "updatedAt", "url", "workflowDatabaseId",
	"workflowName",
}

// runStatuses are gh's --status values (shared.AllStatuses).
var runStatuses = []string{
	"queued", "completed", "in_progress", "requested", "waiting", "pending", "action_required", "cancelled",
	"failure", "neutral", "skipped", "stale", "startup_failure", "success", "timed_out",
}

const (
	runCompleted  = "completed"
	runInProgress = "in_progress"
)

func init() {
	AddCommand(Spec{
		Path: "run list", Aliases: []string{"ls"}, Short: "List recent workflow runs",
		Long: `List recent workflow runs.

Note that providing the ` + "`workflow_name`" + ` to the ` + "`-w`" + ` flag will not fetch disabled workflows.
Also pass the ` + "`-a`" + ` flag to fetch disabled workflow runs using the ` + "`workflow_name`" + ` and the ` + "`-w`" + ` flag.

Runs created by organization and enterprise ruleset workflows will not display a workflow name due to GitHub API limitations.

To see runs associated with a pull request, users should run ` + "`gh pr checks`" + `.
`,
		Access: Read, RepoFlag: true, JSONFields: runFields, Args: NoArgs, Setup: runListSetup,
	})
	AddCommand(Spec{
		Path: "run view", Use: "[<run-id>]", Short: "View a summary of a workflow run",
		Long: `View a summary of a workflow run.

In AgentFS a run or job ID is required, because there is no prompt to select one.

Logs are read from GitHub through the host's provider. When a log archive does not
contain a job's log, ` + "`gh`" + ` fetches that job's log individually; if more than 25 job
logs are missing, the operation fails. Log lines that cannot be associated with a
step appear with the step name ` + "`UNKNOWN STEP`" + `. Log output is capped by the host.
`,
		Example: `# View a specific run
$ gh run view 12345

# View a specific run with specific attempt number
$ gh run view 12345 --attempt 3

# View a specific job within a run
$ gh run view --job 456789

# View the full log for a specific job
$ gh run view --log --job 456789

# Exit non-zero if a run failed
$ gh run view 0451 --exit-status && echo "run pending or passed"
`,
		Access: Read, RepoFlag: true, JSONFields: append(append([]string{}, runFields...), "jobs"), WebFlag: true,
		Args: MaxArgs(1), Setup: runViewSetup,
	})
}

func runListSetup(f *FlagSet) Runner {
	var limit int
	var workflow, branch, user, event, created, commit, status string
	var all bool
	f.Int(&limit, "limit", "L", 20, "Maximum number of runs to fetch")
	f.String(&workflow, "workflow", "w", "", "Filter runs by workflow")
	f.String(&branch, "branch", "b", "", "Filter runs by branch")
	f.String(&user, "user", "u", "", "Filter runs by user who triggered the run")
	f.String(&event, "event", "e", "", "Filter runs by which event triggered the run").ValueName = "event"
	f.String(&created, "created", "", "", "Filter runs by the date it was created").ValueName = "date"
	f.String(&commit, "commit", "c", "", "Filter runs by the SHA of the commit").ValueName = "SHA"
	f.Bool(&all, "all", "a", false, "Include disabled workflows")
	f.Enum(&status, "status", "s", "", runStatuses, "Filter runs by status")
	return func(ctx context.Context, inv *Invocation, _ []string) error {
		if limit < 1 {
			return FlagErrorf("invalid limit: %v", limit)
		}
		repo, err := inv.Repo(ctx)
		if err != nil {
			return err
		}
		reader, err := Capability[scm.RunReader](inv, repo)
		if err != nil {
			return err
		}
		opts := scm.RunListOptions{Branch: branch, User: user, Status: status, Event: event, Created: created, Commit: commit, Limit: limit}
		var selected *scm.Workflow
		if workflow != "" {
			states := []string{"active"}
			if all {
				states = append(states, "disabled_manually", "disabled_inactivity")
			}
			if selected, err = resolveWorkflow(ctx, reader, repo, workflow, states); err != nil {
				return err
			}
			opts.WorkflowID = selected.ID
		}
		runs, err := reader.ListRuns(ctx, repo.FullName(), opts)
		if err != nil {
			return fmt.Errorf("failed to get runs: %w", err)
		}
		if selected != nil {
			for i := range runs {
				runs[i].WorkflowName = selected.Name
			}
		} else if len(runs) > 0 {
			if err := preloadWorkflowNames(ctx, reader, repo, runs); err != nil {
				return fmt.Errorf("failed to get runs: %w", err)
			}
		}
		for i := range runs {
			sanitizeRun(&runs[i])
		}
		if len(runs) == 0 && inv.Exporter == nil {
			return NewNoResultsError("no runs found")
		}
		if inv.Exporter != nil {
			return inv.Exporter.Write(ctx, runs)
		}
		now := inv.Now()
		t := NewTable(inv.Stdout)
		for i := range runs {
			run := &runs[i]
			t.AddField(run.Status)
			t.AddField(run.Conclusion)
			t.AddField(runTitle(run))
			t.AddField(run.WorkflowName)
			t.AddField(run.HeadBranch)
			t.AddField(run.Event)
			t.AddField(strconv.FormatInt(run.ID, 10))
			t.AddField(runDuration(run, now).String())
			t.AddTime(run.StartedTime())
			t.EndRow()
		}
		return t.Render()
	}
}

// runTitle is the display title, falling back to the commit subject.
func runTitle(run *scm.Run) string {
	if run.DisplayTitle != "" {
		return run.DisplayTitle
	}
	if subject, _, _ := strings.Cut(run.HeadCommitMessage, "\n"); subject != "" || len(run.HeadSHA) < 8 {
		return subject
	}
	return run.HeadSHA[:8]
}

// runDuration is gh's Run.Duration: until the last update for a completed
// run, else until now.
func runDuration(run *scm.Run, now time.Time) time.Duration {
	end := run.UpdatedAt
	if run.Status != runCompleted {
		end = now
	}
	d := end.Sub(run.StartedTime())
	if d < 0 {
		return 0
	}
	return d.Round(time.Second)
}

func sanitizeRun(run *scm.Run) {
	for _, s := range []*string{&run.Name, &run.DisplayTitle, &run.HeadBranch, &run.WorkflowName, &run.HeadCommitMessage, &run.Event} {
		*s = sanitizeText(*s)
	}
	for i := range run.Jobs {
		sanitizeJob(&run.Jobs[i])
	}
}

func sanitizeJob(job *scm.Job) {
	job.Name = sanitizeText(job.Name)
	for i := range job.Steps {
		job.Steps[i].Name = sanitizeText(job.Steps[i].Name)
	}
}

// preloadWorkflowNames fills each run's workflow name. A workflow that
// cannot be read (such as an organization ruleset workflow) has no name.
func preloadWorkflowNames(ctx context.Context, reader scm.RunReader, repo *Repo, runs []scm.Run) error {
	workflows, err := reader.Workflows(ctx, repo.FullName())
	if err != nil {
		return err
	}
	names := map[int64]string{}
	for _, wf := range workflows {
		names[wf.ID] = wf.Name
	}
	for i, run := range runs {
		if _, ok := names[run.WorkflowID]; !ok {
			wf, err := reader.Workflow(ctx, repo.FullName(), strconv.FormatInt(run.WorkflowID, 10))
			if httpStatus(err) == 404 {
				names[run.WorkflowID] = ""
				continue
			}
			if err != nil {
				return err
			}
			names[run.WorkflowID] = wf.Name
		}
		runs[i].WorkflowName = names[run.WorkflowID]
	}
	return nil
}

func httpStatus(err error) int {
	if httpErr, ok := errors.AsType[*scm.HTTPError](err); ok {
		return httpErr.StatusCode
	}
	return 0
}

// resolveWorkflow is gh's non-interactive ResolveWorkflow.
func resolveWorkflow(ctx context.Context, reader scm.RunReader, repo *Repo, selector string, states []string) (*scm.Workflow, error) {
	lower := strings.ToLower(selector)
	if _, err := strconv.Atoi(selector); err == nil || strings.HasSuffix(lower, ".yml") || strings.HasSuffix(lower, ".yaml") {
		wf, err := reader.Workflow(ctx, repo.FullName(), selector)
		if err != nil {
			if httpErr, ok := errors.AsType[*scm.HTTPError](err); ok && httpErr.StatusCode == 404 {
				copied := *httpErr
				copied.Message = fmt.Sprintf("workflow %s not found on the default branch", selector)
				return nil, &copied
			}
			return nil, err
		}
		return wf, nil
	}
	workflows, err := reader.Workflows(ctx, repo.FullName())
	if err != nil {
		return nil, fmt.Errorf("couldn't fetch workflows for %s: %w", repo.FullName(), err)
	}
	var matches []scm.Workflow
	for _, wf := range workflows {
		if strings.EqualFold(wf.Name, selector) && containsString(states, wf.State) {
			matches = append(matches, wf)
		}
	}
	switch len(matches) {
	case 0:
		return nil, fmt.Errorf("could not find any workflows named %s", selector)
	case 1:
		return &matches[0], nil
	}
	var msg strings.Builder
	msg.WriteString("could not resolve to a unique workflow; found:")
	for _, wf := range matches {
		msg.WriteString(" " + baseName(wf.Path))
	}
	return nil, errors.New(msg.String())
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func baseName(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

func parseRunID(s string) (int64, bool) {
	id, err := strconv.ParseInt(s, 10, 64)
	return id, err == nil && id > 0
}

func runViewSetup(f *FlagSet) Runner {
	var verbose, exitStatus, log, logFailed bool
	var jobID string
	var attempt int
	f.Bool(&verbose, "verbose", "v", false, "Show job steps")
	f.Bool(&exitStatus, "exit-status", "", false, "Exit with non-zero status if run failed")
	f.String(&jobID, "job", "j", "", "View a specific job ID from a run")
	f.Bool(&log, "log", "", false, "View full log for either a run or specific job")
	f.Bool(&logFailed, "log-failed", "", false, "View the log for any failed steps in a run or specific job")
	f.Int(&attempt, "attempt", "a", 0, "The attempt number of the workflow run").ValueName = "uint"
	return func(ctx context.Context, inv *Invocation, args []string) error {
		if attempt < 0 {
			return FlagErrorf("invalid argument %q for \"-a, --attempt\" flag: strconv.ParseUint: parsing %q: invalid syntax",
				strconv.Itoa(attempt), strconv.Itoa(attempt))
		}
		if len(args) == 0 && jobID == "" {
			return FlagErrorf("run or job ID required when not running interactively")
		}
		var runArg string
		if len(args) > 0 && jobID == "" {
			runArg = args[0]
		}
		if log && logFailed {
			return FlagErrorf("specify only one of --log or --log-failed")
		}
		repo, err := inv.Repo(ctx)
		if err != nil {
			return err
		}
		reader, err := Capability[scm.RunReader](inv, repo)
		if err != nil {
			return err
		}
		v := &runView{inv: inv, reader: reader, repo: repo, attempt: attempt, verbose: verbose, exitStatus: exitStatus}
		var runID int64
		if jobID != "" {
			id, ok := parseRunID(jobID)
			if !ok {
				return fmt.Errorf("failed to get job: invalid job ID %q", jobID)
			}
			job, err := reader.Job(ctx, repo.FullName(), id)
			if err != nil {
				return fmt.Errorf("failed to get job: %w", err)
			}
			sanitizeJob(job)
			v.selectedJob = job
			runID = job.RunID
		} else {
			id, ok := parseRunID(runArg)
			if !ok {
				return fmt.Errorf("failed to get run: invalid run ID %q", runArg)
			}
			runID = id
		}
		run, err := reader.Run(ctx, repo.FullName(), runID, attempt)
		if err != nil {
			return fmt.Errorf("failed to get run: %w", err)
		}
		wf, err := reader.Workflow(ctx, repo.FullName(), strconv.FormatInt(run.WorkflowID, 10))
		if err != nil {
			return fmt.Errorf("failed to get run: %w", err)
		}
		run.WorkflowName = wf.Name
		v.run = run
		if inv.Exporter != nil {
			if inv.Exporter.Has("jobs") {
				if v.jobs, err = reader.RunJobs(ctx, repo.FullName(), run.ID, attempt); err != nil {
					return err
				}
				run.Jobs = v.jobs
			}
			sanitizeRun(run)
			if run.Jobs == nil {
				run.Jobs = []scm.Job{}
			}
			return inv.Exporter.Write(ctx, run)
		}
		if v.selectedJob == nil {
			if v.jobs, err = reader.RunJobs(ctx, repo.FullName(), run.ID, attempt); err != nil {
				return fmt.Errorf("failed to get jobs: %w", err)
			}
			run.Jobs = v.jobs
		} else {
			v.jobs = []scm.Job{*v.selectedJob}
		}
		sanitizeRun(run)
		for i := range v.jobs {
			sanitizeJob(&v.jobs[i])
		}
		if log || logFailed {
			return v.showLogs(ctx, logFailed)
		}
		return v.showSummary(ctx)
	}
}

type runView struct {
	inv         *Invocation
	reader      scm.RunReader
	repo        *Repo
	run         *scm.Run
	jobs        []scm.Job
	selectedJob *scm.Job
	attempt     int
	verbose     bool
	exitStatus  bool
}

// isFailure is gh's shared.IsFailureState.
func isFailure(conclusion string) bool {
	switch conclusion {
	case "action_required", "failure", "startup_failure", "timed_out":
		return true
	}
	return false
}

// runSymbol is gh's shared.Symbol without color.
func runSymbol(status, conclusion string) string {
	if status == runCompleted {
		switch conclusion {
		case "success":
			return "✓"
		case "skipped", "neutral":
			return "-"
		default:
			return "X"
		}
	}
	return "*"
}

// fuzzyAgo is go-gh's text.RelativeTimeAgo, which gh's text.FuzzyAgo uses.
func fuzzyAgo(now, then time.Time) string {
	ago := now.Sub(then)
	about := func(n int, unit string) string { return "about " + Pluralize(n, unit) + " ago" }
	switch {
	case ago < time.Minute:
		return "less than a minute ago"
	case ago < time.Hour:
		return about(int(ago.Minutes()), "minute")
	case ago < 24*time.Hour:
		return about(int(ago.Hours()), "hour")
	case ago < 30*24*time.Hour:
		return about(int(ago.Hours())/24, "day")
	case ago < 365*24*time.Hour:
		return about(int(ago.Hours())/24/30, "month")
	}
	return about(int(ago.Hours()/24/365), "year")
}

// renderJobs is gh's shared.RenderJobs.
func renderJobs(jobs []scm.Job, verbose bool) string {
	lines := []string{}
	for _, job := range jobs {
		elapsed := job.CompletedAt.Sub(job.StartedAt)
		elapsedStr := fmt.Sprintf(" in %s", elapsed)
		if elapsed < 0 {
			elapsedStr = ""
		}
		lines = append(lines, fmt.Sprintf("%s %s%s (ID %d)", runSymbol(job.Status, job.Conclusion), job.Name, elapsedStr, job.ID))
		if verbose || isFailure(job.Conclusion) {
			for _, step := range job.Steps {
				lines = append(lines, fmt.Sprintf("  %s %s", runSymbol(step.Status, step.Conclusion), step.Name))
			}
		}
	}
	return strings.Join(lines, "\n")
}

type jobAnnotation struct {
	scm.Annotation
	jobName string
}

func (v *runView) showSummary(ctx context.Context) error {
	inv, run, repo := v.inv, v.run, v.repo
	prNumber := ""
	if number, err := v.reader.PullRequestForRun(ctx, repo.FullName(), *run); err == nil {
		prNumber = fmt.Sprintf(" %s#%d", repo.FullName(), number)
	} else if ctx.Err() != nil {
		return ctx.Err()
	}
	var artifacts []scm.Artifact
	if v.selectedJob == nil {
		var err error
		if artifacts, err = v.reader.RunArtifacts(ctx, repo.FullName(), run.ID); err != nil {
			return fmt.Errorf("failed to get artifacts: %w", err)
		}
	}
	var annotations []jobAnnotation
	missingAnnotationsPermissions := false
	for _, job := range v.jobs {
		as, err := v.reader.JobAnnotations(ctx, repo.FullName(), job.ID)
		switch status := httpStatus(err); {
		case status == 404:
			continue
		case status == 403:
			missingAnnotationsPermissions = true
		case err != nil:
			return fmt.Errorf("failed to get annotations: %w", err)
		}
		if missingAnnotationsPermissions {
			break
		}
		for _, a := range as {
			a.Message, a.Path = sanitizeText(a.Message), sanitizeText(a.Path)
			annotations = append(annotations, jobAnnotation{a, job.Name})
		}
	}

	var b strings.Builder
	attemptLabel := ""
	if v.attempt > 0 {
		attemptLabel = fmt.Sprintf(" (Attempt #%d)", v.attempt)
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "%s %s %s%s · %d%s\n", runSymbol(run.Status, run.Conclusion), run.HeadBranch, run.WorkflowName, prNumber, run.ID, attemptLabel)
	fmt.Fprintf(&b, "Triggered via %s %s\n", run.Event, fuzzyAgo(inv.Now(), run.StartedTime()))
	b.WriteString("\n")

	if len(v.jobs) == 0 && run.Conclusion == "failure" || run.Conclusion == "startup_failure" {
		b.WriteString("X This run likely failed because of a workflow file issue.\n\n")
		fmt.Fprintf(&b, "For more information, see: %s\n", run.URL)
		if _, err := fmt.Fprint(inv.Stdout, b.String()); err != nil {
			return err
		}
		if v.exitStatus {
			return ErrSilent
		}
		return nil
	}

	if v.selectedJob == nil {
		b.WriteString("JOBS\n")
		b.WriteString(renderJobs(v.jobs, v.verbose) + "\n")
	} else {
		b.WriteString(renderJobs(v.jobs, true) + "\n")
	}

	if missingAnnotationsPermissions {
		b.WriteString("\nANNOTATIONS\n")
		b.WriteString("requesting annotations returned 403 Forbidden as the token does not have sufficient permissions. Note that it is not currently possible to create a fine-grained PAT with the `checks:read` permission.\n")
	} else if len(annotations) > 0 {
		b.WriteString("\nANNOTATIONS\n")
		lines := []string{}
		for _, a := range annotations {
			symbol := "-"
			switch a.Level {
			case "failure":
				symbol = "X"
			case "warning":
				symbol = "!"
			}
			lines = append(lines, fmt.Sprintf("%s %s", symbol, a.Message), fmt.Sprintf("%s: %s#%d\n", a.jobName, a.Path, a.StartLine))
		}
		b.WriteString(strings.Join(lines, "\n") + "\n")
	}

	failed := false
	if v.selectedJob == nil {
		if len(artifacts) > 0 {
			b.WriteString("\nARTIFACTS\n")
			for _, a := range artifacts {
				expired := ""
				if a.Expired {
					expired = " (expired)"
				}
				fmt.Fprintf(&b, "%s%s\n", sanitizeText(a.Name), expired)
			}
		}
		b.WriteString("\n")
		switch {
		case isFailure(run.Conclusion):
			fmt.Fprintf(&b, "To see what failed, try: gh run view %d --log-failed\n", run.ID)
		case len(v.jobs) == 1:
			fmt.Fprintf(&b, "For more information about the job, try: gh run view --job=%d\n", v.jobs[0].ID)
		default:
			b.WriteString("For more information about a job, try: gh run view --job=<job-id>\n")
		}
		fmt.Fprintf(&b, "View this run on GitHub: %s\n", run.URL)
		failed = isFailure(run.Conclusion)
	} else {
		b.WriteString("\n")
		if isFailure(v.selectedJob.Conclusion) {
			fmt.Fprintf(&b, "To see the logs for the failed steps, try: gh run view --log-failed --job=%d\n", v.selectedJob.ID)
		} else {
			fmt.Fprintf(&b, "To see the full job log, try: gh run view --log --job=%d\n", v.selectedJob.ID)
		}
		fmt.Fprintf(&b, "View this run on GitHub: %s\n", run.URL)
		failed = isFailure(v.selectedJob.Conclusion)
	}
	if _, err := fmt.Fprint(inv.Stdout, b.String()); err != nil {
		return err
	}
	if v.exitStatus && failed {
		return ErrSilent
	}
	return nil
}

// errNotFound reports whether err is a 404 from the forge.
func errNotFound(err error) bool { return httpStatus(err) == 404 || errors.Is(err, fs.ErrNotExist) }
