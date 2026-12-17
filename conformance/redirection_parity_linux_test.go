package conformance

import (
	"os"
	"testing"
)

func TestLinuxCacheRedirectPermissions(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("redirection permission oracle requires a non-root user")
	}
	for _, script := range []string{
		"cat <readonly", "wc -c <readonly",
		"echo new >readonly", "echo new >>readonly", ": >readonly", ": >>readonly",
		"echo new >a.txt >readonly", "echo new >readonly >a.txt",
		"echo new 2>diag >readonly; cat diag", "echo new >'read only' || cat 'read only'",
		"{ echo new; } >>readonly", "cat <a.txt >readonly", "echo new 2>readonly",
		"echo new >wide; echo more >>wide; cat <wide",
		"cat <''", "echo new >''",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script, files: []extraFile{
				{name: "readonly", mode: 0444, data: "old\n"},
				{name: "read only", mode: 0444, data: "old\n"},
				{name: "wide", mode: 0666, data: "old\n"},
			}})
		})
	}
}
