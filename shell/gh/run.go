package gh

// Owner: G4 (runs + api). gh run list and gh run view. Job logs are
// fetched through scm.RunReader.JobLog with a byte limit
// (inv.MaxOutput()).

// runFields are the gh --json fields scm.Run exports; run view adds jobs.
var runFields = []string{
	"attempt", "conclusion", "createdAt", "databaseId", "displayTitle", "event", "headBranch",
	"headSha", "name", "number", "startedAt", "status", "updatedAt", "url", "workflowDatabaseId",
	"workflowName",
}

func init() {
	AddCommand(Spec{
		Path: "run list", Aliases: []string{"ls"}, Short: "List recent workflow runs",
		Access: Read, RepoFlag: true, JSONFields: runFields, Args: NoArgs,
	})
	AddCommand(Spec{
		Path: "run view", Use: "[<run-id>]", Short: "View a summary of a workflow run",
		Access: Read, RepoFlag: true, JSONFields: append(append([]string{}, runFields...), "jobs"), WebFlag: true, Args: MaxArgs(1),
	})
}
