package conformance

import "testing"

// The fixture's dir/dangling points to none. Give it a directory target
// with rules that distinguish an explicit operand from a link found by -L.
func TestLinuxCacheRipgrepDirectoryLinkIgnores(t *testing.T) {
	const setup = "mkdir -p dir/.git/info; echo none/exclude >dir/.git/info/exclude; "
	for _, script := range []string{
		"rg --files --sort path dir/dangling",
		"rg --files --sort path ./dir/dangling/sub",
		"rg --files --sort path --ignore-file extra dir/dangling",
		"rg --files --sort path --no-ignore --ignore-file extra dir/dangling",
		"rg --files --sort path -g 'dir/dangling/drop' dir/dangling",
		"rg --files --sort path --no-ignore-parent dir/dangling",
		"mkdir dir/none/.git; rg --files --sort path dir/dangling",
		"mkdir dir/none/.git; rg --files --sort path --no-require-git dir/dangling",
		"rg --files --sort path -L dir",
		"echo '{broken' >>dir/none/.ignore; rg --files --sort path dir/dangling",
		"echo '{broken' >>dir/none/.ignore; rg --files --sort path dir/dangling/sub",
		"echo '{broken' >>dir/none/.ignore; rg --files --sort path dir/dangling/sub dir/none/sub",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, links: true, script: setup + script, files: []extraFile{
				{name: "dir/.ignore", data: "none/drop\ndangling/keep\n"},
				{name: "dir/.rgignore", data: "none/rg\n"}, {name: "dir/none/rg"},
				{name: "dir/.gitignore", data: "none/git\n"}, {name: "dir/none/.ignore", data: "sub/local\n"},
				{name: "dir/none/drop"}, {name: "dir/none/keep"}, {name: "dir/none/git"}, {name: "dir/none/exclude"},
				{name: "dir/none/sub/local"}, {name: "dir/none/sub/keep"}, {name: "extra", data: "dir/dangling/keep\n"},
			}})
		})
	}
}

// Only consecutive directory walks share parent diagnostics. The fixture's
// dir/dangling points to none, so both spellings have the same ancestors.
func TestLinuxCacheRipgrepParentDiagnostics(t *testing.T) {
	for _, operands := range []string{
		"dir/none/p dir/none/q",
		"dir/dangling/p dir/none/q",
		"dir/dangling/p bin dir/none/q",
		"dir/dangling/p a.txt dir/none/q",
		"dir/dangling/p missing dir/none/q",
		"dir/dangling/p - dir/none/q",
		"dir/none dir/dangling/q",
		"dir/none dir/dangling",
	} {
		t.Run(operands, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, links: true, script: "rg --files --sort path " + operands, files: []extraFile{
				{name: "dir/none/.ignore", data: "{broken\ndrop\n"},
				{name: "dir/none/p/keep"}, {name: "dir/none/q/keep"}, {name: "dir/none/q/drop"},
			}})
		})
	}
}

// Moving dir/link makes .git point to ../a.txt, initially a regular file.
// Only a valid marker stops inheritance of the outer repository's rules.
func TestLinuxCacheRipgrepLinkedGitMarker(t *testing.T) {
	const setup = "mkdir -p dir/.git/info; echo exclude >dir/.git/info/exclude; mv dir/link dir/none/.git; "
	const directory = "rm dir/a.txt; mkdir -p dir/a.txt/info; echo own >dir/a.txt/info/exclude; "
	for _, script := range []string{
		"rg --files --sort path dir/dangling/sub",
		"rm dir/a.txt; rg --files --sort path dir/dangling/sub",
		"rm dir/a.txt; mkdir -p dir/a.txt/info/exclude; rg --files --sort path dir/dangling",
		"rm dir/a.txt; mv dir/none/.git dir/none/.gitignore; rg --files --sort path dir/none",
		directory + "rg --files --sort path dir/dangling/sub",
		directory + "rg --files --sort path --no-require-git dir/dangling/sub",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, links: true, script: setup + script, files: []extraFile{
				{name: "dir/.gitignore", data: "git\n"}, {name: "dir/none/.gitignore", data: "local\n"},
				{name: "dir/none/sub/keep"}, {name: "dir/none/sub/git"}, {name: "dir/none/sub/local"},
				{name: "dir/none/sub/exclude"}, {name: "dir/none/sub/own"},
			}})
		})
	}
}

// --no-ignore-parent still discovers the repository and reports malformed
// ancestor rules. Only rules at or below the search root filter the walk.
func TestLinuxCacheRipgrepNoIgnoreParent(t *testing.T) {
	const setup = "mkdir -p .git/info; echo exclude >.git/info/exclude; "
	for _, script := range []string{
		"rg --files --sort path --no-ignore-parent dir",
		"cd dir; rg --files --sort path --no-ignore-parent .",
		"rg --files --sort path --no-ignore-parent --ignore-file extra dir",
		"rg --files --sort path --no-ignore-parent --ignore-parent dir",
		"echo '{broken' >>.ignore; rg --files --sort path --no-ignore-parent dir",
		"echo '{broken' >>.gitignore; rg --files --sort path --no-ignore-parent dir",
		"echo '{broken' >>.ignore; rg --files --sort path --no-ignore-parent --no-ignore-vcs dir",
		"echo '{broken' >>.ignore; rg --files --sort path --no-ignore-parent --no-ignore dir",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: setup + script, files: []extraFile{
				{name: ".ignore", data: "a.txt\n"}, {name: ".gitignore", data: "parent\n"},
				{name: "dir/.gitignore", data: "sub/local\n"}, {name: "dir/sub/.gitignore", data: "nested\n"},
				{name: "dir/sub/parent"}, {name: "dir/sub/exclude"}, {name: "dir/sub/local"}, {name: "dir/sub/nested"},
				{name: "extra", data: "dir/sub/parent\n"},
			}})
		})
	}
}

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

// Globset drops empty alternatives. A bare ** inside a brace group is
// component-local, while **/ and a trailing /** still cross directories.
func TestLinuxCacheRipgrepGlobAlternatives(t *testing.T) {
	const setup = "mkdir -p scan/a/d/e; cd scan; touch a.txt ab.txt ac.txt a/b.txt a/d/b.txt a/d/e/b.txt; "
	scripts := []string{
		`rg --files --sort path -g 'a{,b}.txt'`,
		`rg --files --sort path -g 'a{b,}.txt'`,
		`rg --files --sort path -g 'a{,,b,,c,,}.txt'`,
		`rg --files --sort path -g 'a{,}.txt'`,
		`rg --files --sort path -g 'a{,b}{c,}.txt'`,
		`rg --files --sort path --iglob 'A{B,,C}.TXT'`,
		`touch 'a,.txt'; rg --files --sort path -g 'a{\,,b,}.txt'`,
		`rg --files --sort path -g 'a/{**,x}.txt'`,
		`rg --files --sort path -g 'a/{x,**}/b.txt'`,
		`rg --files --sort path -g 'a/{**/b,x}.txt'`,
		`rg --files --sort path -g 'a/{x,d/**}'`,
		`rg --files --sort path -g 'a/{**/**,b}.txt'`,
		`echo 'a{,b}.txt' >.ignore; rg --files --sort path`,
		`echo 'a/{**,x}.txt' >.ignore; rg --files --sort path`,
		`rg --files --sort path --type-add 'local:a{,b}.txt' -tlocal`,
	}
	// Ripgrep 15 accepts nested groups. Empty groups inside a larger
	// alternative disappear before the enclosing group is evaluated.
	if referenceRGMajor(t) >= 15 {
		scripts = append(scripts, `rg --files --sort path -g 'a{{},b,{c,}}.txt'`)
	}
	for _, script := range scripts {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: setup + script})
		})
	}
}

func TestLinuxCacheRipgrepIgnoreFlagOrder(t *testing.T) {
	const setup = "mkdir -p dir/.git/info; echo exclude >dir/.git/info/exclude; "
	for _, script := range []string{
		"rg --files --sort path --no-ignore-parent --ignore dir",
		"rg --files --sort path --ignore --no-ignore-parent dir",
		"rg --files --sort path --no-ignore-exclude --ignore dir",
		"rg --files --sort path --no-ignore --ignore-vcs dir",
		"rg --files --sort path --no-ignore --ignore-exclude dir",
		"rg --files --sort path --no-ignore --ignore-exclude --ignore-vcs dir",
		"rg --files --sort path --no-ignore --ignore-dot --ignore-parent dir",
		"rg --files --sort path -u --ignore -u dir",
		"rg --files --sort path -uu --no-hidden -u dir",
		"echo '{broken' >>.ignore; rg --files --sort path --no-ignore --ignore-dot dir",
		"echo '{broken' >>.ignore; rg --files --sort path --no-ignore --ignore-dot --ignore-parent dir",
		"echo '{broken' >.gitignore; rg --files --sort path --no-ignore --ignore-vcs dir",
		"echo '{broken' >>dir/.gitignore; rg --files --sort path --no-ignore-vcs --ignore dir",
		"echo '{broken' >>dir/.rgignore; rg --files --sort path --no-ignore-dot --ignore dir",
		"echo '{broken' >>dir/.git/info/exclude; rg --files --sort path --no-ignore-vcs --ignore-exclude dir",
		"echo '{broken' >>dir/.git/info/exclude; rg --files --sort path --no-ignore --ignore-vcs --ignore-exclude dir",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: setup + script, files: []extraFile{
				{name: ".ignore", data: "a.txt\n"}, {name: "dir/.rgignore", data: "dot\n"},
				{name: "dir/.gitignore", data: "vcs\n"}, {name: "dir/.hidden"},
				{name: "dir/dot"}, {name: "dir/vcs"}, {name: "dir/exclude"}, {name: "dir/keep"},
			}})
		})
	}
}

// Outside Git, rg reports malformed .gitignore patterns even when it
// leaves the valid patterns inactive. Only an ancestor error sets status 2.
func TestLinuxRipgrepIgnoreDiagnosticsOutsideRepository(t *testing.T) {
	for _, tc := range []struct{ file, flags string }{
		{".gitignore", "--no-ignore-parent --ignore"},
		{"dir/.gitignore", "--no-ignore --ignore-vcs"},
	} {
		for _, flag := range []string{"", " --no-ignore-messages", " --no-messages", " --no-ignore-vcs", " --no-require-git"} {
			script := "rg --files --sort path " + tc.flags + flag + " dir"
			t.Run(script, func(t *testing.T) {
				runOracle(t, oracleCase{linuxMatrix: true, scratchOnly: true, script: script, files: []extraFile{
					{name: tc.file, data: "F\n{broken\n"}, {name: "dir/F", data: "hit\n"},
				}})
			})
		}
	}
}

func TestLinuxCacheRipgrepUnrestrictedLimit(t *testing.T) {
	for _, script := range []string{
		"rg -uuuu alpha a.txt",
		"rg --unrestricted -u --ignore -uu alpha a.txt",
		"rg -uu --unrestricted --unrestricted alpha a.txt",
		"rg -uuu --unrestricted=s",
		"rg -uuu -u=s",
		"rg -uuuuY",
		"rg -uuuYuu",
		"rg --help -uuuu",
		"echo -u | rg -uuu -e -u",
		"echo -u | rg -uuu -- -u",
		"echo alpha >./-u; rg -uuu -- alpha -u",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}
