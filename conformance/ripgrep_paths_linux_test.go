package conformance

import "testing"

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
