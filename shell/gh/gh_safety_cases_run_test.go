package gh

import (
	"strings"

	"github.com/Suhaibinator/AgentFS/internal/fakegithub"
	"github.com/Suhaibinator/AgentFS/scm/github"
)

// Owner: G4 (runs + api). Extend with every form of gh run list and view,
// including job logs.
var safetyCasesRun = []safetyCase{
	{name: "run read", script: "gh run list; gh run list --json databaseId; gh run view 1; gh run view 1 --log"},
	{name: "run list", setup: seedRuns, script: "gh run list; gh run ls -L 1; gh run list --json " + strings.Join(runFields, ",") +
		"; gh run list -b trunk -u monalisa -s completed -e push --created '>=2021-01-01' -c 1234567890 -a" +
		"; gh run list -w ci.yml; gh run list --workflow CI --jq '.[].databaseId' --json databaseId" +
		"; gh run list --json displayTitle --template '{{range .}}{{.displayTitle}}{{end}}'"},
	{name: "run list errors", setup: seedRuns, script: "gh run list -w nope; gh run list -L 0; gh run list -s bogus; gh run list --web; gh run list -R evil/repo; cd /plain && gh run list"},
	{name: "run view", setup: seedRuns, script: "gh run view 1234; gh run view 1234 -v --exit-status; gh run view --job 20; gh run view 3 --attempt 1" +
		"; gh run view 1234 --json " + strings.Join(append(append([]string{}, runFields...), "jobs"), ",") + "; gh run view 1234 --json jobs --jq '.jobs[].name'"},
	{name: "run logs", setup: seedRunLogs, script: "gh run view 1234 --log; gh run view 1234 --log-failed; gh run view --job 20 --log; gh run view --job 10 --log-failed; gh run view 3 --log"},
	{name: "run log fallback", setup: func(e *testEnv) {
		seedRunLogs(e)
		e.repo.Runs[len(e.repo.Runs)-1].Archive = map[string]string{}
	}, script: "gh run view 1234 --log; gh run view --job 20 --log"},
	{name: "run logs disabled", setup: func(e *testEnv) { seedRuns(e) }, script: "gh run view 1234 --log; gh run view --job 20 --log-failed"},
	{name: "run view errors", setup: seedRuns, script: "gh run view; gh run view 2 --log; gh run view 9; gh run view x; gh run view 1 --log --log-failed; gh run view 1 --web; gh run rerun 1; gh run watch 1"},
}

// seedRuns adds gh's CI workflow with a successful and a failed run.
func seedRuns(e *testEnv) {
	e.repo.Workflows = []*fakegithub.Workflow{{ID: 123, Name: "CI", Path: ".github/workflows/ci.yml", State: "active"}}
	addRun(e, ghTestRun(3, "completed", "success"), successfulJob())
	addRun(e, ghTestRun(2, "in_progress", ""))
	run := addRun(e, ghTestRun(1234, "completed", "failure"), successfulJob(), failedJob())
	run.Artifacts = []fakegithub.Artifact{{Name: "bin", Size: 10}}
	run.Jobs[1].Log = "line \x1b[31mred\x1b[0m\n"
	run.Jobs[0].ID, run.Jobs[0].URL = 11, "https://github.com/jobs/11"
	run.Jobs[0].Steps[0].Name = "step\x1b]0;title\x07"
}

// seedRunLogs is seedRuns with Actions log downloads enabled.
func seedRunLogs(e *testEnv) {
	seedRuns(e)
	e.repo.Runs[len(e.repo.Runs)-1].Archive = ghZipArchive()
	if err := e.provider.WithActionsLogs(github.LogConfig{RedirectOrigins: []string{"https://" + fakegithub.LogHost}, DownloadClient: e.server.LogClient()}); err != nil {
		panic(err)
	}
}
