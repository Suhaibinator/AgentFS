package gh

// Owner: G4 (runs + api). Extend with every form of gh run list and view,
// including job logs.
var safetyCasesRun = []safetyCase{
	{name: "run read", script: "gh run list; gh run list --json databaseId; gh run view 1; gh run view 1 --log"},
}
