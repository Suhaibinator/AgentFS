package gh

// Owner: G3 (issue + repo). Extend with every form of gh repo view.
var safetyCasesRepo = []safetyCase{
	{name: "repo view", script: "gh repo view; gh repo view octo/hello --json name,url; gh repo view evil/repo; gh repo view --web"},
}
