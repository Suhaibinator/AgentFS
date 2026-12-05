package github_test

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/internal/fakegithub"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/github"
)

func seedRuns(server *fakegithub.Server) *fakegithub.Repo {
	repo := server.AddRepo("octo", "hello")
	repo.AddWorkflow(7, "CI", "ci.yml")
	at := time.Date(2024, 5, 1, 12, 0, 0, 0, time.UTC)
	repo.AddRun(&fakegithub.Run{
		ID: 100, WorkflowID: 7, Name: "CI", DisplayTitle: "Fix", HeadBranch: "main", HeadSHA: "abc", Event: "push",
		Status: "completed", Conclusion: "failure", Number: 3, Attempt: 2, Actor: "monalisa", CreatedAt: at, UpdatedAt: at.Add(time.Minute),
		Jobs: []*fakegithub.Job{
			{ID: 1, Name: "build", Status: "completed", Conclusion: "failure", Log: "boom\n", Attempt: 2,
				Steps:       []fakegithub.Step{{Name: "make", Number: 1, Status: "completed", Conclusion: "failure"}},
				StepLogs:    map[int]string{1: "make: error\n"},
				Annotations: []fakegithub.Annotation{{Path: "a.go", StartLine: 3, Level: "failure", Message: "bad"}}},
			{ID: 2, Name: "old build", Status: "completed", Conclusion: "success", Attempt: 1},
		},
		Artifacts: []fakegithub.Artifact{{Name: "bin", Size: 42}},
	})
	repo.AddRun(&fakegithub.Run{ID: 101, WorkflowID: 8, HeadBranch: "dev", Event: "pull_request", Status: "queued", CreatedAt: at.AddDate(0, 0, -10), UpdatedAt: at})
	return repo
}

func TestRunsAgainstFake(t *testing.T) {
	server, provider := fakeForge(t)
	seedRuns(server)
	ctx := context.Background()

	runs, err := provider.ListRuns(ctx, "octo/hello", scm.RunListOptions{})
	if err != nil || len(runs) != 2 || runs[0].ID != 100 || runs[0].WorkflowID != 7 || runs[0].Attempt != 2 || runs[0].HeadCommitMessage != "" {
		t.Fatalf("ListRuns = %+v, %v", runs, err)
	}
	for _, opts := range []scm.RunListOptions{{Branch: "dev"}, {Event: "pull_request"}, {Status: "queued"}, {Created: "<2024-04-25"}, {Limit: 1, Branch: "dev"}} {
		runs, err := provider.ListRuns(ctx, "octo/hello", opts)
		if err != nil || len(runs) != 1 || runs[0].ID != 101 {
			t.Fatalf("ListRuns(%+v) = %+v, %v", opts, runs, err)
		}
	}
	runs, err = provider.ListRuns(ctx, "octo/hello", scm.RunListOptions{WorkflowID: 7})
	if err != nil || len(runs) != 1 || runs[0].ID != 100 {
		t.Fatalf("ListRuns(workflow) = %+v, %v", runs, err)
	}

	run, err := provider.Run(ctx, "octo/hello", 100, 1)
	if err != nil || run.Attempt != 1 || run.URL != "https://github.com/octo/hello/actions/runs/100/attempts/1" {
		t.Fatalf("Run(attempt 1) = %+v, %v", run, err)
	}
	run, err = provider.Run(ctx, "octo/hello", 100, 0)
	if err != nil || run.Attempt != 2 || run.URL != "https://github.com/octo/hello/actions/runs/100" {
		t.Fatalf("Run = %+v, %v", run, err)
	}
	if _, err := provider.Run(ctx, "octo/hello", 999, 0); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing run: %v", err)
	}
	for _, bad := range []int64{0, -1} {
		if _, err := provider.Run(ctx, "octo/hello", bad, 0); err == nil {
			t.Fatalf("Run(%d) succeeded", bad)
		}
	}

	jobs, err := provider.RunJobs(ctx, "octo/hello", 100, 0)
	if err != nil || len(jobs) != 1 || jobs[0].Name != "build" || len(jobs[0].Steps) != 1 || jobs[0].RunID != 100 {
		t.Fatalf("RunJobs = %+v, %v", jobs, err)
	}
	jobs, err = provider.RunJobs(ctx, "octo/hello", 100, 1)
	if err != nil || len(jobs) != 1 || jobs[0].Name != "old build" {
		t.Fatalf("RunJobs(attempt 1) = %+v, %v", jobs, err)
	}
	job, err := provider.Job(ctx, "octo/hello", 1)
	if err != nil || job.RunID != 100 || job.Conclusion != "failure" {
		t.Fatalf("Job = %+v, %v", job, err)
	}

	workflows, err := provider.Workflows(ctx, "octo/hello")
	if err != nil || len(workflows) != 1 || workflows[0].Name != "CI" {
		t.Fatalf("Workflows = %+v, %v", workflows, err)
	}
	for _, selector := range []string{"7", "ci.yml", ".github/workflows/ci.yml"} {
		if wf, err := provider.Workflow(ctx, "octo/hello", selector); err != nil || wf.ID != 7 {
			t.Fatalf("Workflow(%q) = %+v, %v", selector, wf, err)
		}
	}
	if _, err := provider.Workflow(ctx, "octo/hello", "8"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing workflow: %v", err)
	}

	artifacts, err := provider.RunArtifacts(ctx, "octo/hello", 100)
	if err != nil || len(artifacts) != 1 || artifacts[0].Name != "bin" || artifacts[0].SizeInBytes != 42 {
		t.Fatalf("RunArtifacts = %+v, %v", artifacts, err)
	}
	annotations, err := provider.JobAnnotations(ctx, "octo/hello", 1)
	if err != nil || len(annotations) != 1 || annotations[0].Path != "a.go" || annotations[0].StartLine != 3 {
		t.Fatalf("JobAnnotations = %+v, %v", annotations, err)
	}
}

func TestRunLogsAgainstFake(t *testing.T) {
	server, provider := fakeForge(t)
	seedRuns(server)
	ctx := context.Background()

	// Without a host opt-in the signed redirect is not followed.
	if _, err := provider.RunLog(ctx, "octo/hello", 100, 0, 1<<20); err == nil || !strings.Contains(err.Error(), "not enabled log downloads") {
		t.Fatalf("RunLog disabled = %v", err)
	}
	// The default origins for github.com do not include the fake storage.
	if err := provider.WithActionsLogs(github.LogConfig{DownloadClient: server.LogClient()}); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.RunLog(ctx, "octo/hello", 100, 0, 1<<20); err == nil || err.Error() != "GitHub redirected the log download outside the trusted origins" {
		t.Fatalf("RunLog untrusted = %v", err)
	}
	if n := len(server.LogRequests()); n != 0 {
		t.Fatalf("log requests = %d", n)
	}
	for _, bad := range []string{"http://logs.example", "https://logs.example/path", "https://logs.example?x", "https://u@logs.example", "logs.example"} {
		if err := provider.WithActionsLogs(github.LogConfig{RedirectOrigins: []string{bad}}); err == nil {
			t.Errorf("origin %q accepted", bad)
		}
	}
	if err := provider.WithActionsLogs(github.LogConfig{RedirectOrigins: []string{"https://*.actions.fake.test"}, DownloadClient: server.LogClient()}); err != nil {
		t.Fatal(err)
	}

	data, err := provider.RunLog(ctx, "octo/hello", 100, 0, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		files[f.Name] = string(b)
	}
	if files["build/1_make.txt"] != "make: error\n" {
		t.Fatalf("archive = %v", files)
	}
	if _, err := provider.RunLog(ctx, "octo/hello", 100, 0, 10); !errors.Is(err, scm.ErrLogTooLarge) {
		t.Fatalf("RunLog small = %v", err)
	}

	log, truncated, err := provider.JobLog(ctx, "octo/hello", 1, 1<<20)
	if err != nil || truncated || string(log) != "boom\n" {
		t.Fatalf("JobLog = %q %v %v", log, truncated, err)
	}
	log, truncated, err = provider.JobLog(ctx, "octo/hello", 1, 2)
	if err != nil || !truncated || string(log) != "bo" {
		t.Fatalf("JobLog capped = %q %v %v", log, truncated, err)
	}
	if _, _, err := provider.JobLog(ctx, "octo/hello", 999, 10); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("JobLog missing = %v", err)
	}
	for _, r := range server.LogRequests() {
		if r.Host != fakegithub.LogHost || r.Header.Get("Authorization") != "" {
			t.Fatalf("log request = %+v", r)
		}
	}
}
