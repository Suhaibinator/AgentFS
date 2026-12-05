package gh

// Fixtures and expected non-terminal output are copied from GitHub CLI
// v2.106.1 (MIT License, Copyright (c) 2019 GitHub Inc., github.com/cli/cli
// pkg/cmd/run/shared/test.go, pkg/cmd/run/list/list_test.go and
// pkg/cmd/run/view/view_test.go). gh's tests use OWNER/REPO; here the
// repository is octo/hello.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/internal/fakegithub"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/github"
)

var (
	ghRunStart = time.Date(2021, 2, 23, 4, 51, 0, 0, time.UTC)
	// ghRunNow is gh view_test's "notnow".
	ghRunNow = time.Date(2021, 2, 23, 5, 50, 0, 0, time.UTC)
)

func ghTestRun(id int64, status, conclusion string) *fakegithub.Run {
	return ghTestRunWithWorkflow(123, id, status, conclusion, "cool commit")
}

func ghTestRunWithWorkflow(workflowID, id int64, status, conclusion, commit string) *fakegithub.Run {
	return &fakegithub.Run{
		ID: id, WorkflowID: workflowID, CreatedAt: ghRunStart, UpdatedAt: ghRunStart.Add(4*time.Minute + 34*time.Second),
		Status: status, Conclusion: conclusion, Event: "push", HeadBranch: "trunk", HeadCommitMessage: commit,
		HeadSHA: "1234567890", URL: fmt.Sprintf("https://github.com/runs/%d", id), Actor: "monalisa",
	}
}

// ghTestRuns is shared.TestRuns.
func ghTestRuns() []*fakegithub.Run {
	return []*fakegithub.Run{
		ghTestRun(1, "completed", "timed_out"), ghTestRun(2, "in_progress", ""), ghTestRun(3, "completed", "success"),
		ghTestRun(4, "completed", "cancelled"), ghTestRun(1234, "completed", "failure"), ghTestRun(6, "completed", "neutral"),
		ghTestRun(7, "completed", "skipped"), ghTestRun(8, "requested", ""), ghTestRun(9, "queued", ""),
		ghTestRun(10, "completed", "stale"),
	}
}

func ghJob(id int64, name, conclusion string, steps ...fakegithub.Step) *fakegithub.Job {
	return &fakegithub.Job{
		ID: id, Name: name, Status: "completed", Conclusion: conclusion, StartedAt: ghRunStart,
		CompletedAt: ghRunStart.Add(4*time.Minute + 34*time.Second), URL: fmt.Sprintf("https://github.com/jobs/%d", id), Steps: steps,
	}
}

func ghStep(name, conclusion string, number int) fakegithub.Step {
	return fakegithub.Step{Name: name, Status: "completed", Conclusion: conclusion, Number: number}
}

func successfulJob() *fakegithub.Job {
	return ghJob(10, "cool job", "success", ghStep("fob the barz", "success", 1), ghStep("barz the fob", "success", 2))
}

func failedJob() *fakegithub.Job {
	job := ghJob(20, "sad job", "failure", ghStep("barf the quux", "success", 1), ghStep("quux the barf", "failure", 2))
	job.Annotations = []fakegithub.Annotation{{Path: "blaze.py", StartLine: 420, Level: "failure", Message: "the job is sad"}}
	return job
}

func successfulJobWithoutStepLogs() *fakegithub.Job {
	return ghJob(11, "cool job with no step logs", "success", ghStep("fob the barz", "success", 1), ghStep("barz the fob", "success", 2))
}

func failedJobWithoutStepLogs() *fakegithub.Job {
	return ghJob(21, "sad job with no step logs", "failure", ghStep("barf the quux", "success", 1), ghStep("quux the barf", "failure", 2))
}

func legacySuccessfulJobWithoutStepLogs() *fakegithub.Job {
	return ghJob(12, "legacy cool job with no step logs", "success", ghStep("fob the barz", "success", 1), ghStep("barz the fob", "success", 2))
}

func legacyFailedJobWithoutStepLogs() *fakegithub.Job {
	return ghJob(22, "legacy sad job with no step logs", "failure", ghStep("barf the quux", "success", 1), ghStep("quux the barf", "failure", 2))
}

func skippedJob() *fakegithub.Job {
	job := ghJob(13, "cool job", "skipped")
	job.CompletedAt = ghRunStart
	return job
}

// ghZipArchive is view_test's zipArchive.
func ghZipArchive() map[string]string {
	lines := "log line 1\nlog line 2\nlog line 3\n"
	return map[string]string{
		"0_cool job.txt":                                    lines + strings.TrimSuffix(lines, "\n"),
		"cool job/1_fob the barz.txt":                       lines,
		"cool job/2_barz the fob.txt":                       lines,
		"1_sad job.txt":                                     lines + lines,
		"sad job/1_barf the quux.txt":                       lines,
		"sad job/2_quuz the barf.txt":                       lines,
		"2_cool job with no step logs.txt":                  lines,
		"3_sad job with no step logs.txt":                   lines,
		"-9999999999_legacy cool job with no step logs.txt": lines,
		"-9999999999_legacy sad job with no step logs.txt":  lines,
	}
}

func stepOutput(job, step string) string {
	return fmt.Sprintf("%[1]s\t%[2]s\tlog line 1\n%[1]s\t%[2]s\tlog line 2\n%[1]s\t%[2]s\tlog line 3\n", job, step)
}

var (
	coolJobRunLogOutput                     = stepOutput("cool job", "fob the barz") + stepOutput("cool job", "barz the fob")
	quuxTheBarfLogOutput                    = stepOutput("sad job", "quux the barf")
	sadJobRunLogOutput                      = stepOutput("sad job", "barf the quux") + quuxTheBarfLogOutput
	expectedRunLogOutput                    = coolJobRunLogOutput + sadJobRunLogOutput
	coolJobRunWithNoStepLogsLogOutput       = stepOutput("cool job with no step logs", "UNKNOWN STEP")
	sadJobRunWithNoStepLogsLogOutput        = stepOutput("sad job with no step logs", "UNKNOWN STEP")
	legacyCoolJobRunWithNoStepLogsLogOutput = stepOutput("legacy cool job with no step logs", "UNKNOWN STEP")
	legacySadJobRunWithNoStepLogsLogOutput  = stepOutput("legacy sad job with no step logs", "UNKNOWN STEP")
)

// newRunEnv is a test environment with gh's CI workflow and Actions log
// downloads enabled.
func newRunEnv(t *testing.T, configure ...func(*Config)) *testEnv {
	t.Helper()
	e := newTestEnv(t, append([]func(*Config){func(c *Config) { c.Now = func() time.Time { return ghRunNow } }}, configure...)...)
	e.repo.Workflows = []*fakegithub.Workflow{{ID: 123, Name: "CI", Path: ".github/workflows/ci.yml", State: "active"}}
	if err := e.provider.WithActionsLogs(github.LogConfig{RedirectOrigins: []string{"https://" + fakegithub.LogHost}, DownloadClient: e.server.LogClient()}); err != nil {
		t.Fatal(err)
	}
	return e
}

func addRun(e *testEnv, run *fakegithub.Run, jobs ...*fakegithub.Job) *fakegithub.Run {
	run.Jobs = append(run.Jobs, jobs...)
	return e.repo.AddRun(run)
}

func TestRunListMatchesGH(t *testing.T) {
	listNow := func(c *Config) { c.Now = func() time.Time { return ghRunStart.Add(4*time.Minute + 34*time.Second) } }

	t.Run("default arguments nontty", func(t *testing.T) {
		e := newRunEnv(t, listNow)
		for _, run := range ghTestRuns() {
			e.repo.AddRun(run)
		}
		e.expect("gh run list", strings.Join([]string{
			"completed\ttimed_out\tcool commit\tCI\ttrunk\tpush\t1\t4m34s\t2021-02-23T04:51:00Z",
			"in_progress\t\tcool commit\tCI\ttrunk\tpush\t2\t4m34s\t2021-02-23T04:51:00Z",
			"completed\tsuccess\tcool commit\tCI\ttrunk\tpush\t3\t4m34s\t2021-02-23T04:51:00Z",
			"completed\tcancelled\tcool commit\tCI\ttrunk\tpush\t4\t4m34s\t2021-02-23T04:51:00Z",
			"completed\tfailure\tcool commit\tCI\ttrunk\tpush\t1234\t4m34s\t2021-02-23T04:51:00Z",
			"completed\tneutral\tcool commit\tCI\ttrunk\tpush\t6\t4m34s\t2021-02-23T04:51:00Z",
			"completed\tskipped\tcool commit\tCI\ttrunk\tpush\t7\t4m34s\t2021-02-23T04:51:00Z",
			"requested\t\tcool commit\tCI\ttrunk\tpush\t8\t4m34s\t2021-02-23T04:51:00Z",
			"queued\t\tcool commit\tCI\ttrunk\tpush\t9\t4m34s\t2021-02-23T04:51:00Z",
			"completed\tstale\tcool commit\tCI\ttrunk\tpush\t10\t4m34s\t2021-02-23T04:51:00Z",
		}, "\n")+"\n", "", 0)
		reqs := e.server.Requests()
		if len(reqs) != 2 || reqs[0].Path != "/repos/octo/hello/actions/runs" || reqs[0].Query.Encode() != "exclude_pull_requests=true&per_page=20" ||
			reqs[1].Path != "/repos/octo/hello/actions/workflows" || reqs[1].Query.Encode() != "page=1&per_page=100" {
			t.Fatalf("requests = %+v", reqs)
		}
	})

	t.Run("org ruleset workflow shows an empty workflow name", func(t *testing.T) {
		e := newRunEnv(t, listNow)
		e.repo.AddRun(ghTestRunWithWorkflow(456, 1, "completed", "timed_out", "cool commit"))
		e.repo.AddRun(ghTestRun(5, "completed", "failure"))
		e.expect("gh run list",
			"completed\ttimed_out\tcool commit\t\ttrunk\tpush\t1\t4m34s\t2021-02-23T04:51:00Z\n"+
				"completed\tfailure\tcool commit\tCI\ttrunk\tpush\t5\t4m34s\t2021-02-23T04:51:00Z\n", "", 0)
		if n := e.server.Count("GET", "/repos/{owner}/{repo}/actions/workflows/{id}"); n != 1 {
			t.Fatalf("workflow lookups = %d", n)
		}
	})

	t.Run("pagination", func(t *testing.T) {
		e := newRunEnv(t, listNow)
		for i := range int64(110) {
			e.repo.AddRun(ghTestRun(i+1, "in_progress", ""))
		}
		stdout, _, code := e.run("gh run list --limit 101")
		if code != 0 || strings.Count(stdout, "\n") != 101 || !strings.Contains(stdout, "\t101\t") || strings.Contains(stdout, "\t102\t") {
			t.Fatalf("%d %q", code, stdout)
		}
		if n := e.server.Count("GET", "/repos/{owner}/{repo}/actions/runs"); n != 2 {
			t.Fatalf("pages = %d", n)
		}
	})

	t.Run("no results", func(t *testing.T) {
		e := newRunEnv(t)
		e.expect("gh run list", "", "", 0)
		e.expect("gh run list --json databaseId", "[]\n", "", 0)
	})

	t.Run("workflow selector", func(t *testing.T) {
		e := newRunEnv(t, listNow)
		e.repo.Workflows = []*fakegithub.Workflow{{ID: 123, Name: "a workflow", Path: ".github/workflows/flow.yml", State: "active"}}
		for _, run := range []*fakegithub.Run{ghTestRun(2, "in_progress", ""), ghTestRun(3, "completed", "success"), ghTestRun(1234, "completed", "failure")} {
			e.repo.AddRun(run)
		}
		e.repo.AddRun(ghTestRunWithWorkflow(999, 77, "completed", "success", "other"))
		want := "in_progress\t\tcool commit\ta workflow\ttrunk\tpush\t2\t4m34s\t2021-02-23T04:51:00Z\n" +
			"completed\tsuccess\tcool commit\ta workflow\ttrunk\tpush\t3\t4m34s\t2021-02-23T04:51:00Z\n" +
			"completed\tfailure\tcool commit\ta workflow\ttrunk\tpush\t1234\t4m34s\t2021-02-23T04:51:00Z\n"
		e.expect("gh run list -w flow.yml", want, "", 0)
		e.expect("gh run list --workflow 123", want, "", 0)
		e.expect("gh run list --workflow 'A Workflow'", want, "", 0)
		e.expect("gh run list -w nope.yml", "", "HTTP 404: workflow nope.yml not found on the default branch (https://api.github.com/repos/octo/hello/actions/workflows/nope.yml)\n", 1)
	})

	t.Run("disabled workflows need --all", func(t *testing.T) {
		e := newRunEnv(t, listNow)
		e.repo.Workflows = []*fakegithub.Workflow{{ID: 1206, Name: "d. inact", Path: ".github/workflows/disabledInactivity.yml", State: "disabled_inactivity"}}
		for i, commit := range []string{"dicto", "diito", "dics", "dicc", "dicf"} {
			e.repo.AddRun(ghTestRunWithWorkflow(1206, int64(101+i), "completed", "success", commit))
		}
		e.expect("gh run list -w 'd. inact'", "", "could not find any workflows named d. inact\n", 1)
		stdout, _, code := e.run("gh run list -w 'd. inact' --all")
		if code != 0 || !strings.HasPrefix(stdout, "completed\tsuccess\tdicto\td. inact\ttrunk\tpush\t101\t") || strings.Count(stdout, "\n") != 5 {
			t.Fatalf("%d %q", code, stdout)
		}
	})

	t.Run("ambiguous workflow name", func(t *testing.T) {
		e := newRunEnv(t)
		e.repo.Workflows = append(e.repo.Workflows, &fakegithub.Workflow{ID: 124, Name: "ci", Path: ".github/workflows/ci2.yml", State: "active"})
		e.expect("gh run list -w CI", "", "could not resolve to a unique workflow; found: ci.yml ci2.yml\n", 1)
	})

	t.Run("filters", func(t *testing.T) {
		e := newRunEnv(t)
		e.expect("gh run list -b the-branch -u bak1an -s queued -e push --created '>=2023-04-24' -c 1234567890123456789012345678901234567890 -L 5", "", "", 0)
		reqs := e.server.Requests()
		want := "actor=bak1an&branch=the-branch&created=%3E%3D2023-04-24&event=push&exclude_pull_requests=true&head_sha=1234567890123456789012345678901234567890&per_page=5&status=queued"
		if len(reqs) != 1 || reqs[0].Query.Encode() != want {
			t.Fatalf("requests = %+v", reqs)
		}
	})

	t.Run("flag errors", func(t *testing.T) {
		e := newRunEnv(t)
		e.expect("gh run list --limit 0", "", "~invalid limit: 0\n\nUsage:  gh run list [flags]", 1)
		e.expect("gh run list -s bogus", "", "~invalid argument \"bogus\" for \"-s, --status\" flag: valid values are {queued|completed|in_progress|requested|waiting|pending|action_required|cancelled|failure|neutral|skipped|stale|startup_failure|success|timed_out}\n", 1)
		e.expect("gh run list extra", "", "~unknown argument \"extra\"", 1)
		e.expect("gh run list --web", "", "~unknown flag: --web", 1)
		e.expect("gh run list --json", "", "~Specify one or more comma-separated fields for `--json`:\n  attempt\n  conclusion\n", 1)
		e.expect("gh run list --json jobs", "", "~Unknown JSON field: \"jobs\"", 1)
		if n := len(e.server.Requests()); n != 0 {
			t.Fatalf("flag errors sent %d requests", n)
		}
	})
}

func TestRunListJSON(t *testing.T) {
	e := newRunEnv(t)
	run := ghTestRun(3, "completed", "success")
	run.DisplayTitle, run.Name, run.Number, run.Attempt = "Fix things", "CI", 42, 2
	run.StartedAt = ghRunStart.Add(time.Minute)
	e.repo.AddRun(run)
	e.expect("gh run list --json databaseId,displayTitle,workflowName,attempt,number,startedAt,conclusion",
		`[{"attempt":2,"conclusion":"success","databaseId":3,"displayTitle":"Fix things","number":42,"startedAt":"2021-02-23T04:52:00Z","workflowName":"CI"}]`+"\n", "", 0)
	e.expect("gh run list --json databaseId,status --jq '.[] | \"\\(.databaseId) \\(.status)\"'", "3 completed\n", "", 0)
	e.expect(`gh run list --json databaseId,headBranch --template '{{range .}}{{tablerow .databaseId .headBranch}}{{end}}'`, "3  trunk\n", "", 0)
	// Elapsed time runs from the start to the last update of a completed run.
	e.expect("gh run list", "completed\tsuccess\tFix things\tCI\ttrunk\tpush\t3\t3m34s\t2021-02-23T04:52:00Z\n", "", 0)

	full := scm.Run{
		ID: 1, Name: "n", DisplayTitle: "d", HeadBranch: "b", HeadSHA: "s", CreatedAt: ghRunStart, UpdatedAt: ghRunStart,
		StartedAt: ghRunStart, Attempt: 1, Status: "completed", Conclusion: "success", Event: "push", Number: 1,
		WorkflowID: 1, WorkflowName: "w", URL: "u", Jobs: []scm.Job{},
	}
	if missing := MissingJSONFields(full, append(append([]string{}, runFields...), "jobs")); len(missing) > 0 {
		t.Fatalf("missing JSON fields: %v", missing)
	}
}

type runViewCase struct {
	name    string
	setup   func(e *testEnv)
	script  string
	wantOut string
	wantErr string
	code    int
}

func runViewCases(t *testing.T, cases []runViewCase) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newRunEnv(t)
			if c.setup != nil {
				c.setup(e)
			}
			e.expect(c.script, c.wantOut, c.wantErr, c.code)
		})
	}
}

func addPull(e *testEnv, number int, head string) {
	e.repo.Pulls[number] = &fakegithub.Pull{Number: number, Title: "PR", Head: head, Base: "main", State: "OPEN", CreatedAt: ghRunStart}
}

func TestRunViewSummaryMatchesGH(t *testing.T) {
	runViewCases(t, []runViewCase{
		{
			name: "associate with PR",
			setup: func(e *testEnv) {
				addPull(e, 2898, "trunk")
				addRun(e, ghTestRun(3, "completed", "success"), successfulJob())
			},
			script:  "gh run view 3",
			wantOut: "\n✓ trunk CI octo/hello#2898 · 3\nTriggered via push about 59 minutes ago\n\nJOBS\n✓ cool job in 4m34s (ID 10)\n\nFor more information about the job, try: gh run view --job=10\nView this run on GitHub: https://github.com/runs/3\n",
		},
		{
			name: "associate with PR with attempt",
			setup: func(e *testEnv) {
				addPull(e, 2898, "trunk")
				run := addRun(e, ghTestRun(3, "completed", "success"), successfulJob())
				run.Attempt = 3
			},
			script:  "gh run view 3 --attempt 3",
			wantOut: "\n✓ trunk CI octo/hello#2898 · 3 (Attempt #3)\nTriggered via push about 59 minutes ago\n\nJOBS\n✓ cool job in 4m34s (ID 10)\n\nFor more information about the job, try: gh run view --job=10\nView this run on GitHub: https://github.com/runs/3/attempts/3\n",
		},
		{
			name: "pull request from a fork is not associated",
			setup: func(e *testEnv) {
				addPull(e, 2898, "trunk")
				e.repo.Pulls[2898].HeadOwner, e.repo.Pulls[2898].HeadRepo = "fork", "hello"
				addRun(e, ghTestRun(3, "completed", "success"), successfulJob())
			},
			script:  "gh run view 3",
			wantOut: "\n✓ trunk CI · 3\nTriggered via push about 59 minutes ago\n\nJOBS\n✓ cool job in 4m34s (ID 10)\n\nFor more information about the job, try: gh run view --job=10\nView this run on GitHub: https://github.com/runs/3\n",
		},
		{
			name:    "exit status, failed run",
			setup:   func(e *testEnv) { addRun(e, ghTestRun(1234, "completed", "failure"), failedJob()) },
			script:  "gh run view 1234 --exit-status",
			wantOut: "\nX trunk CI · 1234\nTriggered via push about 59 minutes ago\n\nJOBS\nX sad job in 4m34s (ID 20)\n  ✓ barf the quux\n  X quux the barf\n\nANNOTATIONS\nX the job is sad\nsad job: blaze.py#420\n\n\nTo see what failed, try: gh run view 1234 --log-failed\nView this run on GitHub: https://github.com/runs/1234\n",
			code:    1,
		},
		{
			name: "with artifacts",
			setup: func(e *testEnv) {
				run := addRun(e, ghTestRun(3, "completed", "success"))
				run.Artifacts = []fakegithub.Artifact{{Name: "artifact-1"}, {Name: "artifact-2", Expired: true}, {Name: "artifact-3"}}
			},
			script:  "gh run view 3",
			wantOut: "\n✓ trunk CI · 3\nTriggered via push about 59 minutes ago\n\nJOBS\n\n\nARTIFACTS\nartifact-1\nartifact-2 (expired)\nartifact-3\n\nFor more information about a job, try: gh run view --job=<job-id>\nView this run on GitHub: https://github.com/runs/3\n",
		},
		{
			name: "with artifacts and attempt",
			setup: func(e *testEnv) {
				run := addRun(e, ghTestRun(3, "completed", "success"))
				run.Attempt = 3
				run.Artifacts = []fakegithub.Artifact{{Name: "artifact-1"}, {Name: "artifact-2", Expired: true}, {Name: "artifact-3"}}
			},
			script:  "gh run view 3 -a 3",
			wantOut: "\n✓ trunk CI · 3 (Attempt #3)\nTriggered via push about 59 minutes ago\n\nJOBS\n\n\nARTIFACTS\nartifact-1\nartifact-2 (expired)\nartifact-3\n\nFor more information about a job, try: gh run view --job=<job-id>\nView this run on GitHub: https://github.com/runs/3/attempts/3\n",
		},
		{
			name:    "exit status, successful run",
			setup:   func(e *testEnv) { addRun(e, ghTestRun(3, "completed", "success"), successfulJob()) },
			script:  "gh run view 3 --exit-status",
			wantOut: "\n✓ trunk CI · 3\nTriggered via push about 59 minutes ago\n\nJOBS\n✓ cool job in 4m34s (ID 10)\n\nFor more information about the job, try: gh run view --job=10\nView this run on GitHub: https://github.com/runs/3\n",
		},
		{
			name:    "verbose",
			setup:   func(e *testEnv) { addRun(e, ghTestRun(1234, "completed", "failure"), successfulJob(), failedJob()) },
			script:  "gh run view 1234 --verbose",
			wantOut: "\nX trunk CI · 1234\nTriggered via push about 59 minutes ago\n\nJOBS\n✓ cool job in 4m34s (ID 10)\n  ✓ fob the barz\n  ✓ barz the fob\nX sad job in 4m34s (ID 20)\n  ✓ barf the quux\n  X quux the barf\n\nANNOTATIONS\nX the job is sad\nsad job: blaze.py#420\n\n\nTo see what failed, try: gh run view 1234 --log-failed\nView this run on GitHub: https://github.com/runs/1234\n",
		},
		{
			name:    "multiple jobs",
			setup:   func(e *testEnv) { addRun(e, ghTestRun(3, "completed", "success"), successfulJob(), failedJob()) },
			script:  "gh run view 3",
			wantOut: "\n✓ trunk CI · 3\nTriggered via push about 59 minutes ago\n\nJOBS\n✓ cool job in 4m34s (ID 10)\nX sad job in 4m34s (ID 20)\n  ✓ barf the quux\n  X quux the barf\n\nANNOTATIONS\nX the job is sad\nsad job: blaze.py#420\n\n\nFor more information about a job, try: gh run view --job=<job-id>\nView this run on GitHub: https://github.com/runs/3\n",
		},
		{
			name:    "noninteractive with job",
			setup:   func(e *testEnv) { addRun(e, ghTestRun(3, "completed", "success"), successfulJob()) },
			script:  "gh run view --job 10",
			wantOut: "\n✓ trunk CI · 3\nTriggered via push about 59 minutes ago\n\n✓ cool job in 4m34s (ID 10)\n  ✓ fob the barz\n  ✓ barz the fob\n\nTo see the full job log, try: gh run view --log --job=10\nView this run on GitHub: https://github.com/runs/3\n",
		},
		{
			name:    "job takes precedence over run ID",
			setup:   func(e *testEnv) { addRun(e, ghTestRun(3, "completed", "success"), successfulJob()) },
			script:  "gh run view 999 --job=10",
			wantOut: "\n✓ trunk CI · 3\nTriggered via push about 59 minutes ago\n\n✓ cool job in 4m34s (ID 10)\n  ✓ fob the barz\n  ✓ barz the fob\n\nTo see the full job log, try: gh run view --log --job=10\nView this run on GitHub: https://github.com/runs/3\n",
		},
		{
			name:    "failed job with exit status",
			setup:   func(e *testEnv) { addRun(e, ghTestRun(1234, "completed", "failure"), failedJob()) },
			script:  "gh run view -j 20 --exit-status",
			wantOut: "\nX trunk CI · 1234\nTriggered via push about 59 minutes ago\n\nX sad job in 4m34s (ID 20)\n  ✓ barf the quux\n  X quux the barf\n\nANNOTATIONS\nX the job is sad\nsad job: blaze.py#420\n\n\nTo see the logs for the failed steps, try: gh run view --log-failed --job=20\nView this run on GitHub: https://github.com/runs/1234\n",
			code:    1,
		},
		{
			name:    "hide job header, failure",
			setup:   func(e *testEnv) { addRun(e, ghTestRun(123, "completed", "failure")) },
			script:  "gh run view 123",
			wantOut: "\nX trunk CI · 123\nTriggered via push about 59 minutes ago\n\nX This run likely failed because of a workflow file issue.\n\nFor more information, see: https://github.com/runs/123\n",
		},
		{
			name:    "hide job header, startup_failure",
			setup:   func(e *testEnv) { addRun(e, ghTestRun(123, "completed", "startup_failure")) },
			script:  "gh run view 123 --exit-status",
			wantOut: "\nX trunk CI · 123\nTriggered via push about 59 minutes ago\n\nX This run likely failed because of a workflow file issue.\n\nFor more information, see: https://github.com/runs/123\n",
			code:    1,
		},
		{
			name: "annotation endpoint forbidden (fine grained tokens)",
			setup: func(e *testEnv) {
				job := failedJob()
				job.AnnotationsForbidden = true
				addRun(e, ghTestRun(1234, "completed", "failure"), job)
			},
			script:  "gh run view 1234",
			wantOut: "\nX trunk CI · 1234\nTriggered via push about 59 minutes ago\n\nJOBS\nX sad job in 4m34s (ID 20)\n  ✓ barf the quux\n  X quux the barf\n\nANNOTATIONS\nrequesting annotations returned 403 Forbidden as the token does not have sufficient permissions. Note that it is not currently possible to create a fine-grained PAT with the `checks:read` permission.\n\nTo see what failed, try: gh run view 1234 --log-failed\nView this run on GitHub: https://github.com/runs/1234\n",
		},
		{
			name: "Returns error when failing to get annotations",
			setup: func(e *testEnv) {
				addRun(e, ghTestRun(1234, "completed", "failure"), failedJob())
				e.server.FailNext("GET", "/repos/octo/hello/check-runs/20/annotations", 500, "internal server error")
			},
			script:  "gh run view 1234 --exit-status",
			wantErr: "failed to get annotations: HTTP 500 (https://api.github.com/repos/octo/hello/check-runs/20/annotations)\n",
			code:    1,
		},
		{
			name: "in progress run and job",
			setup: func(e *testEnv) {
				job := ghJob(30, "slow job", "")
				job.Status, job.CompletedAt = "in_progress", time.Time{}
				job.Steps = []fakegithub.Step{{Name: "build", Number: 1, Status: "in_progress"}}
				addRun(e, ghTestRun(2, "in_progress", ""), job)
			},
			script:  "gh run view 2 -v",
			wantOut: "\n* trunk CI · 2\nTriggered via push about 59 minutes ago\n\nJOBS\n* slow job (ID 30)\n  * build\n\nFor more information about the job, try: gh run view --job=30\nView this run on GitHub: https://github.com/runs/2\n",
		},
	})
}

func TestRunViewErrors(t *testing.T) {
	runViewCases(t, []runViewCase{
		{name: "blank nontty", script: "gh run view", wantErr: "~run or job ID required when not running interactively\n\nUsage:  gh run view [<run-id>] [flags]", code: 1},
		{name: "log and log-failed", script: "gh run view 3 --log --log-failed", wantErr: "~specify only one of --log or --log-failed\n", code: 1},
		{name: "web refused", script: "gh run view 3 --web", wantErr: "--web is not supported in AgentFS because there is no browser; omit --web to print the result\n", code: 1},
		{name: "web shorthand refused", script: "gh run view 3 -w --log", wantErr: "--web is not supported in AgentFS because there is no browser; omit --web to print the result\n", code: 1},
		{name: "bad attempt", script: "gh run view 3 --attempt -1", wantErr: "~invalid argument \"-1\" for \"-a, --attempt\" flag", code: 1},
		{name: "bad run ID", script: "gh run view abc", wantErr: "failed to get run: invalid run ID \"abc\"\n", code: 1},
		{name: "bad job ID", script: "gh run view --job x", wantErr: "failed to get job: invalid job ID \"x\"\n", code: 1},
		{name: "missing run", script: "gh run view 9", wantErr: "failed to get run: HTTP 404: Not Found (https://api.github.com/repos/octo/hello/actions/runs/9)\n", code: 1},
		{name: "missing job", script: "gh run view --job 9", wantErr: "failed to get job: HTTP 404: Not Found (https://api.github.com/repos/octo/hello/actions/jobs/9)\n", code: 1},
		{name: "two arguments", script: "gh run view 1 2", wantErr: "~accepts at most 1 arg(s), received 2", code: 1},
		{name: "unknown flag", script: "gh run view 1 --watch", wantErr: "~unknown flag: --watch", code: 1},
		{name: "unsupported run subcommand", script: "gh run rerun 1", wantErr: "gh run rerun is not supported in AgentFS; run `gh help` for the supported commands\n", code: 1},
		{
			name:    "run log but run is not done",
			setup:   func(e *testEnv) { addRun(e, ghTestRun(2, "in_progress", "")) },
			script:  "gh run view 2 --log",
			wantErr: "run 2 is still in progress; logs will be available when it is complete\n", code: 1,
		},
		{
			name: "job log but job is not done",
			setup: func(e *testEnv) {
				job := ghJob(20, "sad job", "")
				job.Status = "in_progress"
				addRun(e, ghTestRun(2, "in_progress", ""), job)
			},
			script:  "gh run view --job 20 --log",
			wantErr: "job 20 is still in progress; logs will be available when it is complete\n", code: 1,
		},
		{
			name: "deleted workflow fails like gh",
			setup: func(e *testEnv) {
				addRun(e, ghTestRunWithWorkflow(456, 3, "completed", "success", "x"))
			},
			script:  "gh run view 3",
			wantErr: "failed to get run: HTTP 404: Not Found (https://api.github.com/repos/octo/hello/actions/workflows/456)\n", code: 1,
		},
		{name: "outside a forge mount", script: "cd /plain && gh run list", wantErr: "gh is unavailable for this mount: provider \"memory\" does not support GitHub operations\n", code: 1},
		{name: "unauthorized repository", script: "gh run list -R evil/repo", wantErr: "repository github.com/evil/repo is not authorized for this session; gh can use mounted repositories and those the host allows\n", code: 1},
	})
}

func TestRunViewLogsMatchGH(t *testing.T) {
	withArchive := func(run *fakegithub.Run) *fakegithub.Run {
		run.Archive = ghZipArchive()
		return run
	}
	emptyArchive := func(run *fakegithub.Run) *fakegithub.Run {
		run.Archive = map[string]string{}
		return run
	}
	runViewCases(t, []runViewCase{
		{
			name:    "noninteractive with log",
			setup:   func(e *testEnv) { addRun(e, withArchive(ghTestRun(3, "completed", "success")), successfulJob()) },
			script:  "gh run view --job 10 --log",
			wantOut: coolJobRunLogOutput,
		},
		{
			name: "noninteractive with log and attempt",
			setup: func(e *testEnv) {
				run := addRun(e, withArchive(ghTestRun(3, "completed", "success")), successfulJob())
				run.Attempt = 3
			},
			script:  "gh run view --job 10 --attempt 3 --log",
			wantOut: coolJobRunLogOutput,
		},
		{
			name: "noninteractive with run log",
			setup: func(e *testEnv) {
				addRun(e, withArchive(ghTestRun(3, "completed", "success")), successfulJob(), failedJob())
			},
			script:  "gh run view 3 --log",
			wantOut: expectedRunLogOutput,
		},
		{
			name:    "noninteractive with log-failed",
			setup:   func(e *testEnv) { addRun(e, withArchive(ghTestRun(1234, "completed", "failure")), failedJob()) },
			script:  "gh run view --job 20 --log-failed",
			wantOut: quuxTheBarfLogOutput,
		},
		{
			name: "noninteractive with run log-failed",
			setup: func(e *testEnv) {
				addRun(e, withArchive(ghTestRun(1234, "completed", "failure")), successfulJob(), failedJob())
			},
			script:  "gh run view 1234 --log-failed",
			wantOut: quuxTheBarfLogOutput,
		},
		{
			name: "exit status respected with log-failed, failed run",
			setup: func(e *testEnv) {
				addRun(e, withArchive(ghTestRun(1234, "completed", "failure")), successfulJob(), failedJob())
			},
			script:  "gh run view 1234 --log-failed --exit-status",
			wantOut: quuxTheBarfLogOutput, code: 1,
		},
		{
			name: "exit status respected with log, failed run",
			setup: func(e *testEnv) {
				addRun(e, withArchive(ghTestRun(1234, "completed", "failure")), successfulJob(), failedJob())
			},
			script:  "gh run view 1234 --log --exit-status",
			wantOut: expectedRunLogOutput, code: 1,
		},
		{
			name: "noninteractive with log, with no step logs available (#10551)",
			setup: func(e *testEnv) {
				addRun(e, withArchive(ghTestRun(3, "completed", "success")), successfulJobWithoutStepLogs())
			},
			script:  "gh run view --job 11 --log",
			wantOut: coolJobRunWithNoStepLogsLogOutput,
		},
		{
			name: "noninteractive with log-failed, with no step logs available (#10551)",
			setup: func(e *testEnv) {
				addRun(e, withArchive(ghTestRun(1234, "completed", "failure")), failedJobWithoutStepLogs())
			},
			script:  "gh run view --job 21 --log-failed",
			wantOut: sadJobRunWithNoStepLogsLogOutput,
		},
		{
			name: "noninteractive with run log, with no step logs available (#10551)",
			setup: func(e *testEnv) {
				addRun(e, withArchive(ghTestRun(3, "completed", "success")), successfulJobWithoutStepLogs(), failedJobWithoutStepLogs())
			},
			script:  "gh run view 3 --log",
			wantOut: coolJobRunWithNoStepLogsLogOutput + sadJobRunWithNoStepLogsLogOutput,
		},
		{
			name: "noninteractive with run log-failed, with no step logs available (#10551)",
			setup: func(e *testEnv) {
				addRun(e, withArchive(ghTestRun(1234, "completed", "failure")), successfulJobWithoutStepLogs(), failedJobWithoutStepLogs())
			},
			script:  "gh run view 1234 --log-failed",
			wantOut: sadJobRunWithNoStepLogsLogOutput,
		},
		{
			name: "noninteractive with log, legacy service data, with no step logs available",
			setup: func(e *testEnv) {
				addRun(e, withArchive(ghTestRun(3, "completed", "success")), legacySuccessfulJobWithoutStepLogs())
			},
			script:  "gh run view --job 12 --log",
			wantOut: legacyCoolJobRunWithNoStepLogsLogOutput,
		},
		{
			name: "noninteractive with log-failed, legacy service data, with no step logs available (#10551)",
			setup: func(e *testEnv) {
				addRun(e, withArchive(ghTestRun(1234, "completed", "failure")), legacyFailedJobWithoutStepLogs())
			},
			script:  "gh run view --job 22 --log-failed",
			wantOut: legacySadJobRunWithNoStepLogsLogOutput,
		},
		{
			name: "noninteractive with run log, legacy service data, with no step logs available (#10551)",
			setup: func(e *testEnv) {
				addRun(e, withArchive(ghTestRun(3, "completed", "success")), legacySuccessfulJobWithoutStepLogs(), legacyFailedJobWithoutStepLogs())
			},
			script:  "gh run view 3 --log",
			wantOut: legacyCoolJobRunWithNoStepLogsLogOutput + legacySadJobRunWithNoStepLogsLogOutput,
		},
		{
			name: "noninteractive with run log-failed, legacy service data, with no step logs available (#10551)",
			setup: func(e *testEnv) {
				addRun(e, withArchive(ghTestRun(1234, "completed", "failure")), legacySuccessfulJobWithoutStepLogs(), legacyFailedJobWithoutStepLogs())
			},
			script:  "gh run view 1234 --log-failed",
			wantOut: legacySadJobRunWithNoStepLogsLogOutput,
		},
		{
			name: "noninteractive with log, fallback to retrieve job logs from API (#11169)",
			setup: func(e *testEnv) {
				job := successfulJob()
				job.Log = "blah blah"
				addRun(e, emptyArchive(ghTestRun(3, "completed", "success")), job)
			},
			script:  "gh run view --job 10 --log",
			wantOut: "cool job\tUNKNOWN STEP\tblah blah\n",
		},
		{
			name: "noninteractive with run log, fallback to retrieve job logs from API (#11169)",
			setup: func(e *testEnv) {
				cool, sad := successfulJob(), failedJob()
				cool.Log, sad.Log = "blah blah", "yo yo"
				addRun(e, emptyArchive(ghTestRun(3, "completed", "success")), cool, sad)
			},
			script:  "gh run view 3 --log",
			wantOut: "cool job\tUNKNOWN STEP\tblah blah\nsad job\tUNKNOWN STEP\tyo yo\n",
		},
		{
			name: "noninteractive with log-failed, fallback to retrieve job logs from API (#11169)",
			setup: func(e *testEnv) {
				sad := failedJob()
				sad.Log = "yo yo"
				addRun(e, emptyArchive(ghTestRun(1234, "completed", "failure")), sad)
			},
			script:  "gh run view --job 20 --log-failed",
			wantOut: "sad job\tUNKNOWN STEP\tyo yo\n",
		},
		{
			name: "noninteractive with run log-failed, fallback to retrieve job logs from API (#11169)",
			setup: func(e *testEnv) {
				cool, sad := successfulJob(), failedJob()
				cool.Log, sad.Log = "blah blah", "yo yo"
				addRun(e, emptyArchive(ghTestRun(1234, "completed", "failure")), cool, sad)
			},
			script:  "gh run view 1234 --log-failed",
			wantOut: "sad job\tUNKNOWN STEP\tyo yo\n",
		},
		{
			name: "noninteractive with run log, too many API calls required error (#11169)",
			setup: func(e *testEnv) {
				run := addRun(e, emptyArchive(ghTestRun(3, "completed", "success")))
				for i := range 1 + maxAPILogFetchers {
					job := successfulJob()
					job.ID = int64(i + 100)
					run.Jobs = append(run.Jobs, job)
				}
			},
			script:  "gh run view 3 --log",
			wantErr: "too many API requests needed to fetch logs; try narrowing down to a specific job with the `--job` option\n", code: 1,
		},
		{
			name: "noninteractive with run log-failed, maximum API calls allowed (#11169)",
			setup: func(e *testEnv) {
				run := addRun(e, emptyArchive(ghTestRun(1234, "completed", "failure")))
				for i := range maxAPILogFetchers {
					job := failedJob()
					job.ID, job.Log = int64(i+100), "yo yo"
					run.Jobs = append(run.Jobs, job)
				}
			},
			script:  "gh run view 1234 --log-failed",
			wantOut: strings.Repeat("sad job\tUNKNOWN STEP\tyo yo\n", maxAPILogFetchers),
		},
		{
			name: "job log but job is skipped",
			setup: func(e *testEnv) {
				addRun(e, emptyArchive(ghTestRun(3, "completed", "success")), skippedJob())
			},
			script:  "gh run view --job 13 --log",
			wantOut: "",
		},
		{
			name: "archive built from step logs",
			setup: func(e *testEnv) {
				job := ghJob(40, "build: linux/amd64", "failure", ghStep("Run make", "failure", 1))
				job.StepLogs = map[int]string{1: "make: *** [all] Error 1\r\n"}
				addRun(e, ghTestRun(5, "completed", "failure"), job)
			},
			script:  "gh run view 5 --log-failed",
			wantOut: "build: linux/amd64\tRun make\tmake: *** [all] Error 1\n",
		},
		{
			name: "log not found",
			setup: func(e *testEnv) {
				run := addRun(e, ghTestRun(3, "completed", "success"), successfulJob())
				run.NoLogs = true
			},
			script:  "gh run view 3 --log",
			wantErr: "failed to get run log: log not found\n", code: 1,
		},
	})
}

func TestRunViewLogSafety(t *testing.T) {
	t.Run("escape sequences are neutralized", func(t *testing.T) {
		e := newRunEnv(t)
		job := failedJob()
		job.Log = "normal prefix\x1b]0;HIJACKED TITLE\x07trailing text\n\x1b[31mRED\x1b[0m\u009b2J\n"
		run := addRun(e, ghTestRun(1234, "completed", "failure"), job)
		run.Archive = map[string]string{}
		e.expect("gh run view 1234 --log", "sad job\tUNKNOWN STEP\tnormal prefix^[]0;HIJACKED TITLE^Gtrailing text\nsad job\tUNKNOWN STEP\t^[[31mRED^[[0m^[2J\n", "", 0)
	})

	t.Run("logs are unavailable unless the host enables downloads", func(t *testing.T) {
		e := newTestEnv(t)
		e.repo.Workflows = []*fakegithub.Workflow{{ID: 123, Name: "CI", Path: ".github/workflows/ci.yml", State: "active"}}
		addRun(e, ghTestRun(3, "completed", "success"), successfulJob())
		e.expect("gh run view 3 --log", "", "failed to get run log: GitHub Actions logs are not available: the host has not enabled log downloads for this GitHub provider\n", 1)
		if n := len(e.server.LogRequests()); n != 0 {
			t.Fatalf("log requests = %d", n)
		}
	})

	t.Run("redirects outside the trusted origins are refused", func(t *testing.T) {
		e := newTestEnv(t)
		e.repo.Workflows = []*fakegithub.Workflow{{ID: 123, Name: "CI", Path: ".github/workflows/ci.yml", State: "active"}}
		if err := e.provider.WithActionsLogs(github.LogConfig{RedirectOrigins: []string{"https://logs.example.com"}, DownloadClient: e.server.LogClient()}); err != nil {
			t.Fatal(err)
		}
		addRun(e, ghTestRun(3, "completed", "success"), successfulJob())
		e.expect("gh run view 3 --log", "", "failed to get run log: GitHub redirected the log download outside the trusted origins\n", 1)
		if n := len(e.server.LogRequests()); n != 0 {
			t.Fatalf("log requests = %d", n)
		}
	})

	t.Run("downloads carry no credentials and signed URLs never print", func(t *testing.T) {
		e := newRunEnv(t)
		job := successfulJob()
		job.Log = "hello"
		run := addRun(e, ghTestRun(3, "completed", "success"), job)
		run.Archive = map[string]string{}
		stdout, stderr, code := e.run("gh run view 3 --log")
		if code != 0 || stdout != "cool job\tUNKNOWN STEP\thello\n" || stderr != "" {
			t.Fatalf("%d %q %q", code, stdout, stderr)
		}
		logs := e.server.LogRequests()
		if len(logs) != 2 {
			t.Fatalf("log requests = %+v", logs)
		}
		for _, r := range logs {
			if r.Header.Get("Authorization") != "" || r.Query.Get("sig") == "" {
				t.Fatalf("log request = %+v", r)
			}
		}
		// A failed download reports only the status.
		e.server.FailNext("GET", "/repos/octo/hello/actions/runs/3/logs", 302, "")
		stdout, stderr, code = e.run("gh run view 3 --log")
		if code != 1 || stdout != "" || strings.Contains(stderr, "sig=") || !strings.Contains(stderr, "outside the trusted origins") {
			t.Fatalf("%d %q %q", code, stdout, stderr)
		}
	})

	t.Run("output is capped", func(t *testing.T) {
		e := newRunEnv(t, func(c *Config) { c.MaxOutput = 200 })
		job := failedJob()
		job.Log = strings.Repeat("0123456789\n", 1000)
		run := addRun(e, ghTestRun(1234, "completed", "failure"), job)
		run.Archive = map[string]string{}
		stdout, stderr, code := e.run("gh run view 1234 --log")
		if code != 0 || len(stdout) != 200 || stderr != "gh: log output truncated at 200 bytes; use --job or --log-failed to narrow it\n" {
			t.Fatalf("%d %d %q", code, len(stdout), stderr)
		}
	})

	t.Run("archive decompression is bounded", func(t *testing.T) {
		e := newRunEnv(t, func(c *Config) { c.MaxOutput = 1 << 20 })
		// 16 MiB of one line compresses to a small archive.
		run := addRun(e, ghTestRun(1234, "completed", "failure"), failedJob())
		run.Archive = map[string]string{"0_sad job.txt": strings.Repeat("A", 16<<20)}
		stdout, stderr, code := e.run("gh run view 1234 --log")
		if code != 0 || len(stdout) != 1<<20 || !strings.Contains(stderr, "truncated") {
			t.Fatalf("%d %d %q", code, len(stdout), stderr)
		}
	})

	t.Run("cancellation stops log output", func(t *testing.T) {
		e := newRunEnv(t)
		job := failedJob()
		job.Log = "x"
		run := addRun(e, ghTestRun(1234, "completed", "failure"), job)
		run.Archive = map[string]string{}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, _, code := e.runContext(ctx, "gh run view 1234 --log")
		if code == 0 {
			t.Fatal("canceled run succeeded")
		}
	})
}

func TestRunViewJSON(t *testing.T) {
	e := newRunEnv(t)
	run := addRun(e, ghTestRun(3, "completed", "success"), successfulJob())
	run.Number, run.Name, run.DisplayTitle = 7, "CI", "Title"
	stdout, stderr, code := e.run("gh run view 3 --json databaseId,jobs,workflowName,url,attempt")
	want := `{"attempt":1,"databaseId":3,"jobs":[{"completedAt":"2021-02-23T04:55:34Z","conclusion":"success","databaseId":10,"name":"cool job","startedAt":"2021-02-23T04:51:00Z","status":"completed","steps":[{"completedAt":"0001-01-01T00:00:00Z","conclusion":"success","name":"fob the barz","number":1,"startedAt":"0001-01-01T00:00:00Z","status":"completed"},{"completedAt":"0001-01-01T00:00:00Z","conclusion":"success","name":"barz the fob","number":2,"startedAt":"0001-01-01T00:00:00Z","status":"completed"}],"url":"https://github.com/jobs/10"}],"url":"https://github.com/runs/3","workflowName":"CI"}` + "\n"
	if code != 0 || stdout != want || stderr != "" {
		t.Fatalf("%d\n%s\n%s\n%q", code, stdout, want, stderr)
	}
	// Jobs are fetched only when requested, with gh's page size, and every
	// page is read.
	if n := e.server.Count("GET", "/repos/{owner}/{repo}/actions/runs/{id}/jobs"); n != 1 {
		t.Fatalf("jobs requests = %d", n)
	}
	e.server.ResetRequests()
	e.expect("gh run view 3 --json databaseId --jq .databaseId", "3\n", "", 0)
	if n := e.server.Count("GET", "/repos/{owner}/{repo}/actions/runs/{id}/jobs"); n != 0 {
		t.Fatalf("jobs requests = %d", n)
	}
	for i := range 150 {
		job := successfulJob()
		job.ID = int64(1000 + i)
		run.Jobs = append(run.Jobs, job)
	}
	e.expect("gh run view 3 --json jobs --jq '.jobs | length'", "151\n", "", 0)
	e.expect(`gh run view 3 --json jobs --template '{{range .jobs}}{{if eq .databaseId 10.0}}{{.name}}{{"\n"}}{{end}}{{end}}'`, "cool job\n", "", 0)
	e.expect("gh run view --job 10 --json jobs --jq '.jobs | length'", "151\n", "", 0)
	var decoded map[string]any
	stdout, _, _ = e.run("gh run view 3 --json " + strings.Join(append(append([]string{}, runFields...), "jobs"), ","))
	if err := json.Unmarshal([]byte(stdout), &decoded); err != nil || len(decoded) != len(runFields)+1 {
		t.Fatalf("%v %q", err, stdout)
	}
}
