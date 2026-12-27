package conformance

import "testing"

func TestLinuxCacheSearchDirectoryInput(t *testing.T) {
	for _, script := range []string{
		"grep alpha <dir",
		"grep -Hc alpha - <dir",
		"grep -c alpha - a.txt <dir",
		"grep -L alpha - a.txt - <dir",
		"grep -s -c alpha <dir",
		"grep -q alpha - a.txt <dir",
		"grep -q alpha a.txt - <dir",
		"grep -m0 alpha <dir",
		"grep -f - a.txt <dir",
		"grep -r gamma <dir",
		"grep -r gamma - <dir",
		"grep -c alpha dir a.txt",
		"rg --sort path alpha <dir",
		"rg alpha - <dir",
		"rg --sort path alpha - a.txt <dir",
		"rg --sort path -c --include-zero alpha - <dir",
		"rg --no-messages alpha - <dir",
		"rg --files - <dir",
		"rg -f - a.txt <dir",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}

func TestLinuxCacheSedDirectoryInput(t *testing.T) {
	for _, script := range []string{
		"sed -n p <dir",
		"sed 's/a/b/' - <dir",
		"sed -n p a.txt <dir",
		"sed -n p - a.txt <dir",
		"sed -n p a.txt - b.txt <dir",
		"sed -n p b.txt - <dir",
		"sed -n p - - <dir",
		"sed -n p a.txt dir",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}
