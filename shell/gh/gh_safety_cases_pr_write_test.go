package gh

// Owner: G2 (pr-write). Extend with every form of pr create, edit, ready,
// comment, review, merge, close, reopen and checkout that G2 implements,
// including refused flags (--web, --editor) and policy refusals.
var safetyCasesPRWrite = []safetyCase{
	{name: "pr create", script: "gh pr create --title T --body B; gh pr create; gh pr create --web; gh pr create --editor"},
	{name: "pr comment", setup: seedPull, script: "gh pr comment 1 --body hi; echo hi | gh pr comment 1 --body-file -"},
	{name: "pr edit ready review", setup: seedPull, script: "gh pr edit 1 --title New; gh pr ready 1; gh pr review 1 --approve"},
	{name: "pr gated", setup: seedPull, script: "gh pr merge 1 --squash; gh pr close 1; gh pr reopen 1"},
	{name: "pr checkout", setup: seedPull, script: "gh pr checkout 1"},
}
