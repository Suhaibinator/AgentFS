package gh

// Owner: G2 (pr-write). gh pr create, edit, ready, comment, review, merge,
// close, reopen and checkout.
//
// Policy: create, edit, ready, comment and review are Write (allowed unless
// the host is read-only). merge, close and reopen are Gated and need the
// host to enable them. checkout only changes the mount (Read). Flags that
// widen an operation call inv.Require, for example
// inv.Require("pr merge --delete-branch", Gated).
//
// Retry safety: create treats scm.ErrAlreadyExists for the same head and
// base with matching title and body as success; comment uses
// CreateCommentOnce; edit, ready, review and merge compare current state
// first (see retry.go).

func init() {
	AddCommand(Spec{
		Path: "pr create", Aliases: []string{"new"}, Short: "Create a pull request",
		Access: Write, RepoFlag: true, WebFlag: true, EditorFlag: true, Args: NoArgs,
	})
	AddCommand(Spec{
		Path: "pr edit", Use: "[<number> | <url> | <branch>]", Short: "Edit a pull request",
		Access: Write, RepoFlag: true, Args: MaxArgs(1),
	})
	AddCommand(Spec{
		Path: "pr ready", Use: "[<number> | <url> | <branch>]", Short: "Mark a pull request as ready for review",
		Access: Write, RepoFlag: true, Args: MaxArgs(1),
	})
	AddCommand(Spec{
		Path: "pr comment", Use: "[<number> | <url> | <branch>]", Short: "Add a comment to a pull request",
		Access: Write, RepoFlag: true, WebFlag: true, EditorFlag: true, Args: MaxArgs(1),
	})
	AddCommand(Spec{
		Path: "pr review", Use: "[<number> | <url> | <branch>]", Short: "Add a review to a pull request",
		Access: Write, RepoFlag: true, Args: MaxArgs(1),
	})
	AddCommand(Spec{
		Path: "pr merge", Use: "[<number> | <url> | <branch>]", Short: "Merge a pull request",
		Access: Gated, RepoFlag: true, Args: MaxArgs(1),
	})
	AddCommand(Spec{
		Path: "pr close", Use: "{<number> | <url> | <branch>}", Short: "Close a pull request",
		Access: Gated, RepoFlag: true, Args: ExactArgs(1),
	})
	AddCommand(Spec{
		Path: "pr reopen", Use: "{<number> | <url> | <branch>}", Short: "Reopen a pull request",
		Access: Gated, RepoFlag: true, Args: ExactArgs(1),
	})
	AddCommand(Spec{
		Path: "pr checkout", Aliases: []string{"co"}, Use: "{<number> | <url> | <branch>}",
		Short:  "Check out a pull request in the current mount",
		Access: Read, RepoFlag: true, Args: ExactArgs(1),
	})
}
