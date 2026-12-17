package conformance

import "testing"

// The link starts out pointing at a tracked file. Replace that file with a
// private directory to exercise listing a target absent from the snapshot.
func TestLinuxCacheDirectoryLinkListings(t *testing.T) {
	const replace = "rm a.txt; mkdir -p a.txt/sub; echo private >a.txt/name; touch a.txt/.dot; "
	for _, script := range []string{
		"ls -1 dir/link", "ls -1 dir/link/", "ls -1 dir/link/child",
		"ls -1 dir/dangling", "ls -1 dir/dangling/", "ls -1d dir/dangling",
		"tree dir/link", "tree dir/link/", "tree dir/dangling", "tree -d dir",
		replace + "ls -1 dir/link", replace + "ls -1 dir/link/", replace + "ls -1 dir/link/.",
		replace + "ls -1 dir/link/..", replace + "ls -a dir/link", replace + "ls -A dir/link/",
		replace + "ls -1d dir/link dir/link/", replace + "ls -1 dir/link/name",
		replace + "ls -1 dir/link dir/link/ dir/dangling", replace + "ls -1 dir/link/missing",
		replace + "tree dir/link", replace + "tree -d dir", replace + "tree -d dir/link/",
		replace + "tree -a dir/link/", replace + "tree dir/link/sub",
		replace + "cat dir/link/name; rg --sort path private dir/link/; ls dir/link/",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, links: true, script: script})
		})
	}
}
