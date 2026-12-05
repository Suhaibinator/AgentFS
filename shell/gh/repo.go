package gh

// Owner: G3 (issue + repo). gh repo view. The repository argument is
// resolved with inv.ResolveRepo (authorization included); without one the
// current mount is used.

// repoFields are the gh --json fields scm.Repository exports.
var repoFields = []string{
	"createdAt", "defaultBranchRef", "description", "forkCount", "homepageUrl", "id",
	"isArchived", "isFork", "isPrivate", "name", "nameWithOwner", "owner", "parent",
	"pushedAt", "stargazerCount", "updatedAt", "url", "viewerPermission", "visibility",
}

func init() {
	AddCommand(Spec{
		Path: "repo view", Use: "[<repository>]", Short: "View a repository",
		Access: Read, JSONFields: repoFields, WebFlag: true, Args: MaxArgs(1),
	})
}
