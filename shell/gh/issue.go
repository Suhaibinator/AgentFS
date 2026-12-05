package gh

// Owner: G3 (issue + repo). gh issue list, view, create, comment, close and
// reopen. create and comment are Write; close and reopen are Gated. create
// and comment must be retry safe (FindPrior, CreateCommentOnce).

// issueFields are the gh --json fields scm.Issue exports.
var issueFields = []string{
	"assignees", "author", "body", "closed", "closedAt", "comments", "createdAt", "id",
	"isPinned", "labels", "milestone", "number", "state", "stateReason", "title",
	"updatedAt", "url",
}

func init() {
	AddCommand(Spec{
		Path: "issue list", Aliases: []string{"ls"}, Short: "List issues in a repository",
		Access: Read, RepoFlag: true, JSONFields: issueFields, WebFlag: true, Args: NoArgs,
	})
	AddCommand(Spec{
		Path: "issue view", Use: "{<number> | <url>}", Short: "View an issue",
		Access: Read, RepoFlag: true, JSONFields: issueFields, WebFlag: true, Args: ExactArgs(1),
	})
	AddCommand(Spec{
		Path: "issue create", Aliases: []string{"new"}, Short: "Create a new issue",
		Access: Write, RepoFlag: true, WebFlag: true, EditorFlag: true, Args: NoArgs,
	})
	AddCommand(Spec{
		Path: "issue comment", Use: "{<number> | <url>}", Short: "Add a comment to an issue",
		Access: Write, RepoFlag: true, WebFlag: true, EditorFlag: true, Args: ExactArgs(1),
	})
	AddCommand(Spec{
		Path: "issue close", Use: "{<number> | <url>}", Short: "Close issue",
		Access: Gated, RepoFlag: true, Args: ExactArgs(1),
	})
	AddCommand(Spec{
		Path: "issue reopen", Use: "{<number> | <url>}", Short: "Reopen issue",
		Access: Gated, RepoFlag: true, Args: ExactArgs(1),
	})
}
