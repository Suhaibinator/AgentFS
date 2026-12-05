package gh

// Owner: G1 (pr-read). Extend with every form of pr list, view, diff,
// checks and status that G1 implements, including --json/--jq/--template,
// selectors (number, URL, branch, -R) and refused flags.
var safetyCasesPRRead = []safetyCase{
	{name: "pr list", setup: seedPull, script: "gh pr list; gh pr list --json number,title --jq '.[].title'; gh pr ls -R octo/hello"},
	{name: "pr view", setup: seedPull, script: "gh pr view 1; gh pr view feature --json number; gh pr view https://github.com/octo/hello/pull/1"},
	{name: "pr diff", setup: seedPull, script: "gh pr diff 1; gh pr diff 1 --web"},
	{name: "pr checks", setup: seedPull, script: "gh pr checks 1; gh pr checks 1 --json name,state"},
	{name: "pr status", setup: seedPull, script: "gh pr status; gh pr status --json number"},
}

func seedPull(e *testEnv) { e.server.AddPull(e.repo, "feature", "Add feature", "Body") }
