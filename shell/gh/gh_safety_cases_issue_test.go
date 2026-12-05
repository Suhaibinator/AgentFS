package gh

import "github.com/Suhaibinator/AgentFS/shell"

// Owner: G3 (issue + repo). Extend with every form of the issue commands
// G3 implements.
var safetyCasesIssue = []safetyCase{
	{name: "issue read", setup: seedIssue, script: "gh issue list; gh issue view 1; gh issue view 1 --json title --jq .title"},
	{name: "issue write", setup: seedIssue, script: "gh issue create --title T --body B; gh issue comment 1 --body hi; gh issue create --editor"},
	{name: "issue gated", setup: seedIssue, script: "gh issue close 1; gh issue reopen 1"},
	{name: "issue list filters", setup: seedIssue, script: "gh issue ls -s all -L 5 -A monalisa -a @me --mention x; gh issue list --app bot; " +
		"gh issue list -l bug -m v1 -S 'crash sort:created-asc' --type Bug; gh issue list -s closed --json " + issueFieldList() + "; " +
		"gh issue list --json number --template '{{range .}}{{.number}}{{end}}'; gh issue list --web"},
	{name: "issue list refusals", setup: seedIssue, script: "gh issue list -S 'repo:evil/x'; gh issue list -S 'a ) OR ( b'; gh issue list -S is:pr; " +
		"gh issue list -L 0; gh issue list -A a --app b; gh issue list -R evil/repo; gh issue list -R https://evil.example/o/r"},
	{name: "issue view forms", setup: seedIssue, script: "gh issue view '#1' --comments; gh issue view https://github.com/octo/hello/issues/1 --json " + issueFieldList() +
		"; gh issue view 1 --comments --json title; gh issue view x; gh issue view 1 --web; gh issue view https://github.com/evil/repo/issues/1"},
	{name: "issue create forms", setup: seedIssueMetadata, script: "printf body > b.md; gh issue new -t T -F b.md -l bug -a @me -m v1; echo hi | gh issue create -t T -F -; " +
		"gh issue create -t T; gh issue create -t T -b B -p x; gh issue create -t T -b B --type x; gh issue create -t T -b B --parent 1; " +
		"gh issue create -t T -b B --blocked-by 1; gh issue create -t T -b B --blocking 1; gh issue create -t T -b B --attach x.png; " +
		"gh issue create --recover x; gh issue create -t T -b B -T tpl; gh issue create -t T -b B --web; gh issue create -t T -F /etc/passwd"},
	{name: "issue comment forms", setup: seedIssue, script: "echo hi | gh issue comment 1 -F -; gh issue comment https://github.com/octo/hello/issues/1 -b hi; " +
		"gh issue comment 1; gh issue comment 1 --edit-last -b x; gh issue comment 1 --delete-last --yes; gh issue comment 1 --attach x; " +
		"gh issue comment 1 --web; gh issue comment 1 --editor; gh issue comment https://github.com/evil/repo/issues/1 -b x"},
	{name: "issue close reopen enabled", setup: func(e *testEnv) { seedIssue(e); enableIssueStateChanges(e) }, script: "gh issue close 1 --duplicate-of 1; " +
		"gh issue close 1 --duplicate-of https://github.com/evil/repo/issues/2; gh issue close 1 --duplicate-of 3; gh issue close 1 -c bye -r 'not planned'; " +
		"gh issue close 1; gh issue reopen 1 -c back; gh issue reopen 1; gh issue close 1 --duplicate-of 2; gh issue close 3; gh issue reopen 3"},
}

func seedIssue(e *testEnv) { e.server.AddIssue(e.repo, "Bug", "Body") }

func seedIssueMetadata(e *testEnv) {
	seedIssue(e)
	e.server.AddLabel(e.repo, "bug", "", "d73a4a")
	e.server.AddMilestone(e.repo, "v1")
}

// enableIssueStateChanges re-registers gh with issue close and reopen
// enabled, and adds an issue and a pull request to close.
func enableIssueStateChanges(e *testEnv) {
	e.server.AddIssue(e.repo, "Other", "")
	e.server.AddPull(e.repo, "feature", "PR", "")
	e.config.Enable = append(e.config.Enable, "issue close", "issue reopen")
	e.engine = shell.New()
	Register(e.engine, e.config)
}

func issueFieldList() string {
	out := ""
	for i, f := range issueFields {
		if i > 0 {
			out += ","
		}
		out += f
	}
	return out
}
