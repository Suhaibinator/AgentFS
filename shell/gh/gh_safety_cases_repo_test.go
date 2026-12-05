package gh

import "strings"

// Owner: G3 (issue + repo). Extend with every form of gh repo view.
var safetyCasesRepo = []safetyCase{
	{name: "repo view", script: "gh repo view; gh repo view octo/hello --json name,url; gh repo view evil/repo; gh repo view --web"},
	{name: "repo view forms", setup: seedRepoReadme, script: "gh repo view -b feature; gh repo view hello; gh repo view github.com/octo/hello --json " +
		strings.Join(repoFields, ",") + "; gh repo view https://github.com/octo/hello --json name --jq .name; gh repo view octo/hello --json bogus; " +
		"gh repo view a/b/c/d; gh repo view https://evil.example/o/r; cd /plain && gh repo view; cd / && gh repo view octo/hello"},
}

func seedRepoReadme(e *testEnv) {
	e.server.SetReadme(e.repo, "", "README.md", "# hello\n\x1b[31mred\x1b[0m")
}
