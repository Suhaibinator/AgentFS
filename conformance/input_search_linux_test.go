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
		"sed -n '$p' - a.txt <dir",
		"sed -n '$p' a.txt - b.txt <dir",
		"sed -n '$p' a.txt empty - <dir",
		"sed -n '1,$p' a.txt - b.txt <dir",
		"sed -n '4,$p' a.txt - <dir",
		"sed -n '3d;$p' a.txt - <dir",
		"sed -n '$p' a.txt dir b.txt",
		"sed -n '2p' b.txt a.txt",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}

func TestLinuxCacheSedFileInputs(t *testing.T) {
	for _, script := range []string{
		"sed -n p a.txt missing b.txt",
		"sed -n p '' 'missing file' a.txt",
		"sed -n p a.txt/child a.txt/child/../b.txt",
		"sed -i s/a/b/ missing",
		"sed -i s/a/b/ <dir",
		"sed -i s/a/b/ ./dir/",
		"mkdir 'test dir'; sed -i s/a/b/ 'test dir'",
		"sed -i s/a/b/ - <a.txt",
		"echo alpha >./-; sed -i s/a/b/ - <a.txt; cat ./-",
		"sed -n p dir/link", "sed -n p dir/dangling",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, links: true, script: script})
		})
	}
}
