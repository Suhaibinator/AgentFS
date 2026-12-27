package conformance

import "testing"

// A recursive content search skips its own open output. An explicit
// operand can read the old content, and --files still lists the path.
func TestLinuxCacheRipgrepOpenOutput(t *testing.T) {
	for _, script := range []string{
		"echo foo >a; rg --sort path foo . >results; cat results",
		"printf 'foo%9000s\\n' x >a; rg --sort path foo . >results; wc -c <results",
		"echo foo-old >results; rg --sort path foo . >>./results",
		"echo foo-old >results; rg --sort path foo >>results",
		"echo foo-old >results; rg --sort path foo results >>results",
		"echo foo >a; echo foo-old >results; rg --sort path foo . results >>results",
		"echo foo >a; rg --files --sort path . >results",
		"echo foo-old >results; rg --sort path --files-without-match other . >>results",
		"{ echo foo-old; mv results saved; echo foo-new >results; rg --sort path foo .; } >results",
		"{ echo foo-old; rm results; echo foo-new >results; rg --sort path foo .; } >results",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: "mkdir scan; cd scan; " + script})
		})
	}
	runOracle(t, oracleCase{linuxMatrix: true, links: true,
		script: "rm dir/dangling; rg --follow --sort path alpha dir >>a.txt"})
}

// Ripgrep treats a nested '[' as a class member. The first closing ']'
// ends the class and a second ']' matches a literal byte in the filename.
func TestLinuxCacheRipgrepGlobClasses(t *testing.T) {
	for _, script := range []string{
		`rg --files --sort path -g '??[[:digit:]].txt'`,
		`rg --files --sort path -g '[[=é=]].txt'`,
		`rg --files --sort path -g '??[0-9].txt'`,
		`touch 'éd].txt' 'é[].txt'; rg --files --sort path -g '??[[:digit:]].txt'`,
		`touch '=].txt' '[].txt'; rg --files --sort path -g '[[=é=]].txt'`,
		`touch 'x].txt' x.txt; rg --files --sort path -g '[[.x.]].txt'`,
		`touch '].txt' x.txt; rg --files --sort path -g '[!]].txt'`,
		`touch a.txt b.txt c.txt; rg --files --sort path -g '[a-c-b].txt'`,
		`rg --files --sort path -g '[é-è].txt'`,
		`rg --files --sort path -g '[z-a'`,
		`touch '}.txt' ',.txt' é.txt; rg --files --sort path -g '{[},],é}.txt'`,
		`touch 'd].txt' 1.txt; echo '[[:digit:]].txt' >.ignore; rg --files --sort path`,
		`touch '=].txt' é.txt; rg --files --sort path --type-add 'local:[[=é=]].txt' -tlocal`,
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: "mkdir scan; cd scan; touch é1.txt; " + script})
		})
	}
}
