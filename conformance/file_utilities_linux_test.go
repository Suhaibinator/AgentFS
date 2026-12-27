package conformance

import (
	"os"
	"testing"
)

func TestLinuxCacheFindUtilities(t *testing.T) {
	for _, script := range []string{
		"mkdir d; touch d/file; find d -type d -size +0c",
		"find dir emptydir -type d -size +0c | sort",
		"find dir emptydir -type d -size 0c",
		"find dir emptydir -type d -empty -size +0c | sort",
		"mkdir d; : >zero; find d zero -size -1c",
		"test -s dir && [ -s emptydir ] && [[ -s . ]] && echo ok",
		"find . -maxdepth 0 -delete", "find -maxdepth 0 -delete -print",
		"find . -maxdepth 1 -name . -delete -print",
		"find ./ -maxdepth 0 -delete", "find dir/. -maxdepth 0 -delete",
		"find dir/.. -maxdepth 0 -delete", "find dir -maxdepth 0 -delete",
		"find dir -delete; find . -maxdepth 0 -delete",
		// Starting paths have stat data before the expression runs.
		"find z -print -exec echo x \\; -size +0c -delete >z; cat z",
		"echo x >a; touch z; find z -exec cp a z \\; -size +0c -delete; cat z",
		"echo x >a; touch z; find z -exec cp a z \\; -empty -print",
		"touch z; find z -delete -size 0c -print",
		"touch z; find z -exec rm z \\; -newer z -print; echo $?",
		// A directory entry can defer the stat until its first size test.
		"mkdir d; touch d/z; find d -type f -exec cp a.txt {} \\; -size +0c -print",
		"mkdir d; touch d/z; find d -type f -empty -exec cp a.txt {} \\; -size 0c -print",
		"mkdir d; touch d/z; find d -type f -size 0c -delete -empty -print",
		"mkdir d; touch d/z; find d -type f -exec rm {} \\; -size 0c -print",
		"mkdir d; touch d/z; find d -mindepth 1 -delete -size 0c -o -exec touch marker \\;",
		"mkdir d; touch d/z; find d -mindepth 1 -delete -empty -o -print",
		"mkdir d; touch d/z; find d -mindepth 1 -delete -newer d -o -print",
		"mkdir d; touch d/z; find d -mindepth 1 -delete -size 0c -o -empty -o -print",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script})
		})
	}
	for _, locale := range []string{"C", "C.UTF-8"} {
		for _, script := range []string{
			"find glyphs -name '?.txt' | sort", "find glyphs -name '??.txt' | sort",
			"find glyphs -name 'é.txt'", "find glyphs -iname 'é.TXT' | sort",
			"find glyphs -path 'glyphs/?.txt' | sort", "find glyphs -ipath 'GLYPHS/??.txt' | sort",
			"find glyphs -name '[é].txt'", "find glyphs -name '[[:alpha:]].txt' | sort",
			"find glyphs -name '[[:blank:]].txt' | sort", "find glyphs -name '[![:space:]].txt' | sort",
			"find glyphs -name '[[:punct:]].txt' | sort", "find glyphs -name '[[:graph:]].txt' | sort",
			"find glyphs -name '[[=a=].txt' | sort", "find glyphs -name '[[:alpha:].txt' | sort",
			"find glyphs -name '[a-[:alpha:]].txt' | sort", "find glyphs -name '[!a-[:digit:]].txt' | sort",
			"touch 'glyphs/l].txt' glyphs/b.txt; find glyphs -name '[abc-[:alpha:]].txt' | sort",
			"find glyphs -name '[a[=é=]].txt' | sort", "find glyphs -name '[a[=ab=]].txt' | sort",
			"find glyphs -name '[a[:upper:][=é=]].txt' | sort",
			"find glyphs -name '[a[:bad:]A].txt' | sort", "find glyphs -name '[a[.bad.]A].txt' | sort",
			"find glyphs -name '[!a[:bad:]A].txt' | sort", "find glyphs -iname '[a[:bad:]K].txt' | sort",
			"find glyphs -name '[z-aa].txt' | sort", "find glyphs -name '[!z-a].txt' | sort",
			"find glyphs -name '[[=é=]].txt' | sort", "find glyphs -iname '[![=é=]].TXT' | sort",
			"find glyphs -name '[[=a=]].txt' | sort", "find glyphs -name '[[.é.]].txt' | sort",
			"find glyphs -name '[[.a.]-[.z.]].txt' | sort", "find glyphs -name '[![:word:]].txt' | sort",
			"find glyphs -iname '[[:upper:]].TXT' | sort", "find glyphs -ipath 'GLYPHS/[[:lower:]].txt' | sort",
			"find glyphs -iname '[A-a].TXT' | sort", "find glyphs -iname '[a-z].txt' | sort",
			"find glyphs -iname 'Σ.txt' | sort", "find glyphs -iname '[[=a=]].TXT' | sort",
			"find glyphs -iname '[[.a.]-[.z.]].TXT' | sort", "find glyphs -iname '[k[:lower:]].TXT' | sort",
			"find glyphs -iname '[[.A.]-[.Z.]].txt' | sort", "find glyphs -iname '[A-[.z.]].txt' | sort",
			"find glyphs -iname '[![:space:]a-z].TXT' | sort", "find glyphs -iname '[a-z[:digit:]].txt' | sort",
		} {
			t.Run(locale+"/"+script, func(t *testing.T) {
				runOracle(t, oracleCase{linuxMatrix: true, prime: true, utf8: locale != "C",
					script: "set -o pipefail; " + script, files: []extraFile{
						{name: "glyphs/a.txt"}, {name: "glyphs/é.txt"}, {name: "glyphs/É.txt"},
						{name: "glyphs/A.txt"}, {name: "glyphs/!.txt"}, {name: "glyphs/٢.txt"},
						{name: "glyphs/\u3000.txt"}, {name: "glyphs/\u00a0.txt"}, {name: "glyphs/ .txt"},
						{name: "glyphs/İ.txt"}, {name: "glyphs/σ.txt"}, {name: "glyphs/ς.txt"},
						{name: "glyphs/[a.txt"}, {name: "glyphs/a].txt"}, {name: "glyphs/[=.txt"},
						{name: "glyphs/=].txt"}, {name: "glyphs/[].txt"},
						{name: "glyphs/K.txt"}, {name: "glyphs/K.txt"}, {name: "glyphs/ſ.txt"},
					}})
			})
		}
	}
}

func TestLinuxCacheMissingEditOperands(t *testing.T) {
	for _, script := range []string{
		"rm -f ''", "rm '' -f", "rm -rf -- '' b.txt", "rm ''", "mkdir -p ''",
		"rm missing", "rm -- -missing", "rm dir/missing", "rm missing/../a.txt",
		"rm a.txt/child", "rm a.txt/child/ghost", "rm a.txt/../b.txt", "rm a.txt/",
		"rm 'read only'", "rm \"quote's\"", "rm 'first\nsecond'", "rm 'é'",
		"LC_ALL=C.UTF-8 rm 'é'", "touch \"bad'path/file\"", "touch 'missing/\tname'",
		// GNU rm -f treats a non-directory component like a missing path,
		// even if a later ".." would erase the offending component.
		"rm -f a.txt/", "rm -f dir/a.txt/ghost", "rm -f a.txt/child/../ghost",
		"rm -f a.txt/../b.txt", "rm -rf a.txt/. missing/..", "rm -f a.txt/child b.txt",
		"rm -f missing/../a.txt", "rm -f dir", "rm -f .", "rm -rf dir/.",
		"touch -c ''", "touch --no-create -- '' missing a.txt", "touch '' second",
		"touch -", "touch -- -", "touch -c -", "touch ./-", "touch - another",
		"touch - >>b.txt", "{ echo first; mv out renamed; touch -; echo last; } >out",
		"{ rm out; touch -; } >out", "touch - | cat",
		"touch -c missing/../a.txt/child", "touch -c dir/missing/../../a.txt/child",
		"touch -c missing/../a.txt", "touch -c missing/../a.txt/child second",
		"touch -c a.txt/child", "touch -c a.txt/child/../file",
		"touch missing/../a.txt/child", "touch a.txt/child", "touch missing/child second",
		"touch a.txt/", "touch -c a.txt/.", "touch missing/",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script})
		})
	}
}

func TestLinuxCacheMoveWorkingDirectory(t *testing.T) {
	for _, script := range []string{
		"cd dir/sub; mv ../../dir ../../renamed; cat ../a.txt; pwd -P",
		"cd dir; mv ../dir ../emptydir; cat a.txt; echo \"$PWD\"; pwd -P",
		"base=$PWD; cd dir; mv ../dir \"$base/b.txt\" ../emptydir; cat ../b.txt; pwd -P",
		"cd dir; mv ../dir ../new; mv ../new ../again; cat a.txt; pwd; pwd -P; echo \"$PWD\"",
		"cd dir/sub; mv ../../dir ../../moved; pwd -PL; echo \"$(pwd -P)\"; pwd; pwd -P | cat; pwd; pwd -LP; pwd; echo \"$PWD\"",
		"cd dir; PWD=custom; mv ../dir ../moved; echo \"$PWD\"; pwd -P; cd ..; echo \"$OLDPWD\"",
		"cd dir/sub; mv ../../dir ../../moved; cd ..; cat a.txt; echo \"$PWD/$OLDPWD\"",
		"cd dir; { read first; mv ../dir ../moved; echo replaced >a.txt; cat; } <a.txt; pwd -P",
		"cd dir; result=$(cd ..; mv dir moved; cat moved/a.txt); echo \"$result\"; cat a.txt; pwd -P",
		"cd dir; { cd ..; mv dir moved; echo ready; } | { read line; cat a.txt; }; cat a.txt; pwd -P",
		"cd dir; mv ../dir ../moved | cat; cat a.txt; pwd -P",
		"cd dir; timeout 5 mv ../dir ../moved; cat a.txt; pwd -P",
		"cd dir; mv ../dir ../moved; cd .; echo \"$PWD/$OLDPWD\"",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script})
		})
	}
	t.Run("restored", func(t *testing.T) {
		runOracle(t, oracleCase{linuxMatrix: true, calls: []string{
			"cd dir/sub; mv ../../dir ../../moved",
			"cat ../a.txt; echo \"$PWD\"; pwd -P; echo write >file",
			"cat file; cd ../..; cat moved/sub/file",
		}})
	})
}

func TestLinuxCacheTransferOperands(t *testing.T) {
	for _, script := range []string{
		"cp missing saved", "cp ./missing .", "cp -f missing/../a.txt b.txt",
		"cp a.txt/ copied", "cp dir/a.txt/child root", "cp -r dir/nonexistent/. saved",
		"cp '' b.txt", "cp a.txt ''", "cp '' ''", "cp 'first\nsecond' out",
		"cp a.txt ./a.txt", "cp ./a.txt .", "cp -r dir/sub dir", "cp -r dir/. dir",
		"cp a.txt missing/", "cp a.txt missing/child", "cp a.txt missing/../b.txt",
		"cp a.txt a.txt/child", "cp a.txt dir/a.txt/", "cp a.txt a.txt/child/ghost",
		"cp dir saved", "cp dir a.txt", "cp -r dir/ a.txt", "cp -r dir missing/child",
		"cp a.txt b.txt missing", "cp a.txt b.txt a.txt", "mkdir d; mkdir d/a.txt; cp a.txt d",
		"mv missing new", "mv '' new", "mv dir ''", "mv a.txt ''", "mv a.txt .",
		"mv a.txt/ b.txt", "mv a.txt missing/", "mv a.txt missing/foo", "mv a.txt a.txt/child",
		"mv a.txt missing/../b.txt", "mv dir dir/sub", "mv dir ./dir", "mv dir a.txt",
		"mv dir/. new", "mv dir/sub/.. emptydir", "mv dir/. b.txt",
		"mv a.txt b.txt missing", "mv a.txt b.txt a.txt", "mkdir d; mkdir d/a.txt; mv a.txt d",
		"mkdir d; mkdir d/dir; touch d/dir/b; mv dir d",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script})
		})
	}
}

func TestLinuxCacheRecreatedWorkingDirectory(t *testing.T) {
	const move = `base=$PWD; cd dir; mv ../dir ../emptydir; `
	const recreate = `mkdir -p "$base/dir/sub"; echo replacement >"$base/dir/a.txt"; `
	for _, command := range []string{
		"cat a.txt; cd .; cat a.txt",
		"pwd -P; cat a.txt; cd sub; cat ../a.txt",
		"cd -L sub; cat ../a.txt",
		"cd -P sub; cat ../a.txt",
		"cd -P sub; cd ..; cat a.txt",
		"CDPATH=. cd sub; cat ../a.txt",
		"PWD=custom cd sub; cat ../a.txt",
		"mkdir only; cd only",
		"cd ..; ls -1",
		"cd -P ..; ls -1",
	} {
		t.Run(command, func(t *testing.T) {
			// If the old path exists, even Bash pwd -P can print it.
			// Inspect relative files to check the actual directory and
			// return to a known path for the oracle's final pwd.
			script := move + recreate + command + `; echo "$PWD/$OLDPWD"; pwd -P; cd "$base"`
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
	runOracle(t, oracleCase{linuxMatrix: true, script: move + "pwd -P; " + recreate + "cd sub; cat ../a.txt; pwd -P"})
}

func TestLinuxCacheCopyModes(t *testing.T) {
	for _, script := range []string{
		"cp wide new", "cp -f wide new", "cp open-exe new",
		"cp -r src copy", "cp -r src/. emptydir", "mv wide renamed",
		"cp bin/exe wide", "cp -f bin/exe wide",
		"mv bin/exe readonly", "cp readonly new",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script, files: []extraFile{
				{name: "wide", mode: 0666, data: "editable\n"},
				{name: "open-exe", mode: 0777, data: "run\n"},
				{name: "src/child", mode: 0666, data: "child\n"},
				{name: "readonly", mode: 0444, data: "old\n"},
			}})
		})
	}
}

func TestLinuxCacheCopyReadOnly(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("copy permission oracle requires a non-root user")
	}
	for _, script := range []string{
		"cp bin/exe readonly", "cp bin/exe ./readonly", "cp bin/exe dir",
		"cp -f bin/exe readonly", "cp -f bin/exe dir", "cp -f wide readonly",
		"cp -r bin/. dir", "cp -rf bin/. dir", "cp -r bin other", "cp -rf bin other",
		"cp bin/exe readonly; cat readonly", "cp -f bin/exe readonly; cat readonly",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script, files: []extraFile{
				{name: "wide", mode: 0666, data: "editable\n"},
				{name: "readonly", mode: 0444, data: "old\n"},
				{name: "dir/exe", mode: 0444, data: "old\n"},
				{name: "other/bin/exe", mode: 0444, data: "old\n"},
			}})
		})
	}
}

func TestLinuxCacheCopyReadDenied(t *testing.T) {
	for _, script := range []string{
		"cp blocked/file saved", "cp ./blocked/file b.txt", "cp -f blocked/file readonly",
		"cp -rf blocked/. emptydir", "cp blocked/file /dev/null",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, denied: "blocked/file", files: []extraFile{
				{name: "blocked/file", data: "unreadable\n"},
				{name: "readonly", mode: 0444, data: "keep\n"},
			}})
		})
	}
}
