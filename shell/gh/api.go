package gh

// Owner: G4 (runs + api). gh api is restricted to GET requests against
// repository-scoped REST paths of authorized repositories (see
// scm.APIReader). It defines its own --jq and --template flags (gh api has
// no --json) and formats with inv.FilterJQ and inv.RenderTemplate.

func init() {
	AddCommand(Spec{
		Path: "api", Use: "<endpoint>", Short: "Make an authenticated GitHub API request (GET only)",
		Access: Read, Args: ExactArgs(1),
	})
}
