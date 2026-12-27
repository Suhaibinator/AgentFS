package conformance

import (
	"os"
	"testing"
)

func TestLinuxCacheFindUtilities(t *testing.T) {
	for _, script := range []string{
		"find . -maxdepth 0 -delete", "find -maxdepth 0 -delete -print",
		"find . -maxdepth 1 -name . -delete -print",
		"find ./ -maxdepth 0 -delete", "find dir/. -maxdepth 0 -delete",
		"find dir/.. -maxdepth 0 -delete", "find dir -maxdepth 0 -delete",
		"find dir -delete; find . -maxdepth 0 -delete",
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
		} {
			t.Run(locale+"/"+script, func(t *testing.T) {
				runOracle(t, oracleCase{linuxMatrix: true, prime: true, utf8: locale != "C",
					script: "set -o pipefail; " + script, files: []extraFile{
						{name: "glyphs/a.txt"}, {name: "glyphs/é.txt"}, {name: "glyphs/É.txt"},
					}})
			})
		}
	}
}

func TestLinuxCacheMissingEditOperands(t *testing.T) {
	for _, script := range []string{
		"rm -f ''", "rm '' -f", "rm -rf -- '' b.txt", "rm ''", "mkdir -p ''",
		// GNU rm -f treats a non-directory component like a missing path,
		// even if a later ".." would erase the offending component.
		"rm -f a.txt/", "rm -f dir/a.txt/ghost", "rm -f a.txt/child/../ghost",
		"rm -f a.txt/../b.txt", "rm -rf a.txt/. missing/..", "rm -f a.txt/child b.txt",
		"rm -f missing/../a.txt", "rm -f dir", "rm -f .", "rm -rf dir/.",
		"touch -c ''", "touch --no-create -- '' missing a.txt", "touch '' second",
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
