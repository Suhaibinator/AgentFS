package conformance

import "testing"

// The final tree comparison checks that the private modes survive the
// initial archive preparation, every cache state and a session restore.
func TestLinuxCachePrivateModes(t *testing.T) {
	runOracle(t, oracleCase{
		linuxMatrix: true, prime: true,
		script: "cat readonly writable; rg --sort path -n sample .",
		files: []extraFile{
			{name: "readonly", data: "sample one\n", mode: 0444},
			{name: "writable", data: "sample two\n", mode: 0666},
		},
	})
}
