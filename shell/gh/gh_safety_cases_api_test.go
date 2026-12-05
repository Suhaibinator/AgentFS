package gh

// Owner: G4 (runs + api). Extend with every form of gh api, including
// refused methods, hosts, paths and fields.
var safetyCasesAPI = []safetyCase{
	{name: "api", script: "gh api repos/octo/hello; gh api user; gh api -X POST repos/octo/hello/issues; gh api https://evil.example/x; gh api graphql -f query=x"},
}
