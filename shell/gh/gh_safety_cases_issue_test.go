package gh

// Owner: G3 (issue + repo). Extend with every form of the issue commands
// G3 implements.
var safetyCasesIssue = []safetyCase{
	{name: "issue read", setup: seedIssue, script: "gh issue list; gh issue view 1; gh issue view 1 --json title --jq .title"},
	{name: "issue write", setup: seedIssue, script: "gh issue create --title T --body B; gh issue comment 1 --body hi; gh issue create --editor"},
	{name: "issue gated", setup: seedIssue, script: "gh issue close 1; gh issue reopen 1"},
}

func seedIssue(e *testEnv) { e.server.AddIssue(e.repo, "Bug", "Body") }
