package gh

// Owner: G1 (pr-read). gh pr list, view, diff, checks and status.
//
// Each command below is registered with its gh usage, flags common to the
// framework (-R, --json/--jq/--template, --web) and policy. Setup is nil, so
// the command reports "not implemented yet". To implement one, add a Setup
// that defines the command's own flags and returns a Runner; see
// CONVENTIONS.md in the gh-native scratchpad and pr_read_test.go.

// prFields are the gh --json fields scm.PullRequest exports.
var prFields = []string{
	"additions", "assignees", "author", "baseRefName", "baseRefOid", "body", "changedFiles",
	"closed", "closedAt", "comments", "commits", "createdAt", "deletions", "files",
	"fullDatabaseId", "headRefName", "headRefOid", "headRepository", "headRepositoryOwner",
	"id", "isCrossRepository", "isDraft", "labels", "latestReviews", "maintainerCanModify",
	"mergeCommit", "mergeStateStatus", "mergeable", "mergedAt", "mergedBy", "milestone",
	"number", "reviewDecision", "reviewRequests", "reviews", "state", "statusCheckRollup",
	"title", "updatedAt", "url",
}

// checkFields are gh pr checks --json fields.
var checkFields = []string{
	"bucket", "completedAt", "description", "event", "link", "name", "startedAt", "state", "workflow",
}

func init() {
	AddCommand(Spec{
		Path: "pr list", Aliases: []string{"ls"}, Short: "List pull requests in a repository",
		Access: Read, RepoFlag: true, JSONFields: prFields, WebFlag: true, Args: NoArgs,
	})
	AddCommand(Spec{
		Path: "pr view", Use: "[<number> | <url> | <branch>]", Short: "View a pull request",
		Access: Read, RepoFlag: true, JSONFields: prFields, WebFlag: true, Args: MaxArgs(1),
	})
	AddCommand(Spec{
		Path: "pr diff", Use: "[<number> | <url> | <branch>]", Short: "View changes in a pull request",
		Access: Read, RepoFlag: true, WebFlag: true, Args: MaxArgs(1),
	})
	AddCommand(Spec{
		Path: "pr checks", Use: "[<number> | <url> | <branch>]", Short: "Show CI status for a single pull request",
		Access: Read, RepoFlag: true, JSONFields: checkFields, WebFlag: true, Args: MaxArgs(1),
	})
	AddCommand(Spec{
		Path: "pr status", Short: "Show status of relevant pull requests",
		Access: Read, RepoFlag: true, JSONFields: prFields, Args: NoArgs,
	})
}
