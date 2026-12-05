package gh

import (
	"strings"
	"time"

	"github.com/Suhaibinator/AgentFS/internal/fakegithub"
	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/vfs"
)

// Owner: G2 (pr-write). Every form of pr create, edit, ready, comment,
// review, merge, close, reopen and checkout that G2 implements, including
// refused flags (--web, --editor, interactive-only flags), policy refusals
// and retried invocations.
var safetyCasesPRWrite = []safetyCase{
	{name: "pr create", setup: writeSetup(), script: "gh pr create --title T --body B; gh pr create; gh pr create --web; gh pr create --editor"},
	{name: "pr create metadata", setup: writeSetup(),
		script: "gh pr create -t T -b B -l bug -a @me -r hubot,octo/core -m v1 -d --no-maintainer-edit -B main -H feature"},
	{name: "pr create body file", setup: writeSetup(),
		script: "printf 'body\\n' > /repo/b.md; gh pr create -t T -F b.md; gh pr create -t T -F /repo/missing.md; echo hi | gh pr create -t T -F - -H other"},
	{name: "pr create fill and dry run", setup: writeSetup(),
		script: "gh pr create --fill --dry-run; gh pr create --fill-verbose --dry-run; gh pr create --fill-first --dry-run; " +
			"gh pr create -t T -b B --dry-run -l bug -a @me; gh pr create --fill -H other"},
	{name: "pr create refusals", setup: writeSetup(),
		script: "gh pr create --recover x; gh pr create --fill --fill-first; gh pr create -t T -b B -T t.md; gh pr create -t T -b B --attach a.png; " +
			"gh pr create -t T -b B -p P; gh pr create -t T -b B -H evil:x; gh pr create -t T -b B -H main; gh pr create -t T -b B -l nope; " +
			"gh pr create -t T -b B -r @copilot; gh pr create -t T -b B -R evil/repo; cd /plain && gh pr create -t T -b B"},
	{name: "pr create unpushed", setup: func(e *testEnv) {
		writeSetup()(e)
		e.state.Pending["/repo"] = []vfs.LocalCommit{{ID: "1", Message: "wip"}}
	}, script: "gh pr create -t T -b B; gh pr create -t T -b B -H other"},
	{name: "pr create retry", setup: func(e *testEnv) {
		writeSetup()(e)
		e.server.AddPull(e.repo, "feature", "T", "B")
		e.withInvocation("inv", e.server.Now().Add(-time.Minute), true)
	}, script: "gh pr create -t T -b B -l bug; gh pr create -t Other -b B"},
	{name: "pr comment", setup: seedPull, script: "gh pr comment 1 --body hi; echo hi | gh pr comment 1 --body-file -"},
	{name: "pr comment refusals", setup: seedPull,
		script: "gh pr comment 1; gh pr comment 1 --web; gh pr comment 1 -e; gh pr comment 1 --edit-last -b x; gh pr comment 1 --delete-last; " +
			"gh pr comment 1 --attach a.png; gh pr comment -R octo/hello -b x; gh pr comment 1 -F nope.md"},
	{name: "pr comment retry", setup: func(e *testEnv) {
		seedPull(e)
		e.withInvocation("inv", e.server.Now(), true)
	}, script: "gh pr comment 1 -b once; gh pr comment 1 -b once"},
	{name: "pr edit ready review", setup: seedPull, script: "gh pr edit 1 --title New; gh pr ready 1; gh pr review 1 --approve"},
	{name: "pr edit forms", setup: writeSetupSeeded(),
		script: "gh pr edit 1 -b B --add-label bug --add-assignee @me --add-reviewer hubot -m v1 -B develop; gh pr edit feature --remove-label bug " +
			"--remove-assignee @me --remove-reviewer hubot --remove-milestone; echo x | gh pr edit -F -; gh pr edit 1; gh pr edit 1 --add-project P; gh pr edit 1 -m nope"},
	{name: "pr ready forms", setup: writeSetupSeeded(),
		script: "gh pr ready --undo; gh pr ready 1 --undo; gh pr ready https://github.com/octo/hello/pull/1; gh pr ready -R octo/hello"},
	{name: "pr review forms", setup: func(e *testEnv) {
		writeSetup()(e)
		e.server.AddPull(e.repo, "feature", "Add feature", "Body").Author = "hubot"
	}, script: "gh pr review -a; gh pr review 1 -c -b x; gh pr review 1 -r -F /repo/r.md; echo y | gh pr review 1 -r -F -; " +
		"gh pr review 1; gh pr review 1 -c; gh pr review 1 -a -r; gh pr review -R octo/hello -a"},
	{name: "pr gated", setup: seedPull, script: "gh pr merge 1 --squash; gh pr close 1; gh pr reopen 1"},
	{name: "pr merge forms", setup: writeSetupSeeded("pr merge", "pr merge --admin"),
		script: "gh pr merge 1; gh pr merge 1 -m -s; gh pr merge 1 --auto -s; gh pr merge 1 -s -d; gh pr merge 1 -s -A a@b.c; " +
			"gh pr merge 1 -r --match-head-commit 0; gh pr merge 1 -s --admin -t S -b B; gh pr merge 1 -s"},
	{name: "pr merge delete branch", setup: writeSetupSeeded("pr merge", "pr merge --delete-branch"),
		script: "cd /plain && gh pr merge -R octo/hello 1 --merge --delete-branch"},
	{name: "pr close reopen forms", setup: writeSetupSeeded("pr close", "pr reopen", "pr close --delete-branch"),
		script: "gh pr close 1 -c bye; gh pr close 1; gh pr reopen 1 -c back; gh pr reopen 1; " +
			"cd /plain && gh pr close -R octo/hello 1 -d; gh pr close; gh pr close 1 2"},
	{name: "pr checkout", setup: seedPull, script: "gh pr checkout 1"},
	{name: "pr checkout forms", setup: func(e *testEnv) {
		writeSetup()(e)
		e.server.AddPull(e.repo, "feature", "Add feature", "Body")
		e.server.AddCrossRepoPull(e.repo, "hubot", "patch", "Fork", "")
	}, script: "gh pr co feature; gh pr checkout; gh pr checkout 2; gh pr checkout 1 -b x; gh pr checkout 1 --worktree /w; " +
		"gh pr checkout 1 --detach; cd /plain && gh pr checkout -R octo/hello 1"},
}

// writeSetup seeds the fake for pull request writes and enables gated
// operations.
func writeSetup(enabled ...string) func(*testEnv) {
	return func(e *testEnv) {
		if len(enabled) > 0 {
			e.config.Enable = append(e.config.Enable, enabled...)
			e.engine = shell.New()
			Register(e.engine, e.config)
		}
		e.repo.Branches["feature"] = strings.Repeat("b", 40)
		e.repo.Branches["other"] = strings.Repeat("c", 40)
		e.repo.Branches["develop"] = strings.Repeat("d", 40)
		e.server.DefineLabel(e.repo, "bug", "d73a4a", "")
		e.server.DefineMilestone(e.repo, "v1")
		e.server.AddUser("hubot", "Hubot")
		e.server.DefineTeam("octo", "core", "Core")
		e.server.SetCompare(e.repo, "main", "feature",
			fakegithub.CompareCommit{SHA: "1", Message: "One\n\nBody one"}, fakegithub.CompareCommit{SHA: "2", Message: "Two"})
		e.server.SetCompare(e.repo, "main", "other", fakegithub.CompareCommit{SHA: "3", Message: "Only"})
	}
}

func writeSetupSeeded(enabled ...string) func(*testEnv) {
	return func(e *testEnv) {
		writeSetup(enabled...)(e)
		seedPull(e)
	}
}
