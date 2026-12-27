package conformance

import (
	"os"
	"strings"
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
		"{ cp -f b.txt readonly; echo more >readonly; cat; } <readonly",
		"{ echo new >readonly || cat; } <readonly",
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

func TestLinuxCacheRedirectOutput(t *testing.T) {
	for _, script := range []string{
		"{ echo first; seen=$(cat out); } >out; echo \"$seen\"",
		"{ echo first; test -s out && echo second; seen=$(wc -c <out); } >out; echo \"$seen\"",
		"{ echo first; cp out snapshot; echo second; } >out; cat snapshot out",
		"{ echo first; seen=$(cat a.txt); echo second; } >>a.txt; echo \"$seen\"",
		"{ echo first; echo second >>out; echo third; } >out; cat out",
		"{ echo first; echo second >out; echo third; } >>out; cat out",
		"{ echo first; : >out; echo third; } >out; cat out",
		"{ echo first; echo second >&2; seen=$(cat out); } >out 2>&1; echo \"$seen\"",
		"{ echo first; echo x >&2; seen=$(cat out); } >out 2>out; echo \"$seen\"",
		"{ echo first; echo x >&2; seen=$(cat out); } >out 2>>out; echo \"$seen\"",
		"{ echo first; echo second | cat; seen=$(cat out); } >out; echo \"$seen\"",
		"f() { echo first; seen=$(cat out); echo last; }; f >out; echo \"$seen\"",
		"{ echo first; { read value; echo next; read other; } <out; } >out; echo \"$value/$other\"",
		"{ echo first; rm out; echo last; } >out; test ! -e out",
		"{ echo first; rm out; echo new >out; echo last; } >out; cat out",
		"{ echo first; mv out saved; echo new >out; echo last; } >out; cat saved out",
		"{ echo first; mv dir moved; echo last; } >dir/out; cat moved/out",
		"{ echo first; mv b.txt out; echo last; } >out; cat out",
		"{ echo first; cp a.txt out; echo last; } >out; cat out",
		"{ echo first; sed -i s/first/changed/ out; echo last; } >out; cat out",
		"{ echo first; find out -delete; echo last; } >out; test ! -e out",
		"rm -r . 2>err; cat err",
		"rm -r ./dir/.. b.txt 2>err; cat err",
		"{ rm -r . b.txt; echo after >&2; } 2>>a.txt; cat a.txt",
		"rm -r . missing 2>out; cat out",
		"{ echo first; echo next | tee -a out >/dev/null; echo last; } >>out; cat out",
		"{ echo first; echo next | tee out >/dev/null; echo last; } >out; cat out",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script})
		})
	}
}

func TestLinuxCacheBufferedUtilityOutput(t *testing.T) {
	for _, script := range []string{
		"echo x >f; head -n 3 <f >>f; cat f",
		"echo x >f; sed -n '1,3p' <f >>f; cat f",
		"printf 'a\\na\\nb\\na\\n' >f; uniq -d <f >>f; cat f",
		"echo x >f; { head -n 3; wc -c; } <f >>f; cat f",
		"echo x >f; { head -n 3; head -n 1; } <f >>f; cat f",
		"echo foo >a; touch z; sed -n p a z >z; cat z",
		"echo foo >a; head -n 1 a z >z; cat z",
		"echo foo >a; tail -n 1 a z >z; cat z",
		"echo foo >a; cut -c1 a z >z; cat z",
		"echo foo >a; nl a z >z; cat z",
		"echo foo >a; find a z -size +0c -print -delete >z; cat z",
		"echo foo >a; { echo saved; find a z -size +0c -print; } >z; cat z",
		"echo foo >a; find a z -print -exec wc -c z \\; >z; cat z",
		"echo foo >a; find a z -print -exec wc -c z {} + >z; cat z",
		"echo foo >a; find a z -print -exec cat z \\; >z; cat z",
		"echo x >f; sed -n p f missing >out 2>&1; cat out",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script})
		})
	}
}

func TestLinuxCacheUniqBlockOutput(t *testing.T) {
	// The first two repeated groups produce identical output. When both
	// become visible before EOF they form a third group in the same file.
	line := strings.Repeat("a", 8191) + "\n"
	pair := line + line
	files := []extraFile{
		{name: "f", data: pair + "x\n" + pair + "b\n"},
		{name: "plain", data: "b\n" + strings.Repeat("a", 4094) + "\n"},
	}
	for _, script := range []string{
		"uniq -d <f >>f; wc -lc <f",
		"uniq -d f >>f; wc -lc <f",
		"uniq -cd ./f >>f; wc -lc <f",
		"uniq -cd - <f >>f; wc -lc <f",
		"uniq -d f >other; wc -lc <other",
		// Plain uniq prints the first distinct line before reading ahead.
		"uniq <plain >>plain; wc -lc <plain",
		"uniq plain >>plain; wc -lc <plain",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, files: files, script: script})
		})
	}
}

func TestLinuxCacheBufferedDiagnostics(t *testing.T) {
	for _, command := range []string{
		"head -n1 a missing", "tail -n1 a missing", "cut -c1 a missing", "nl a missing",
		"grep x a missing", "grep x a binary", "sed -n p a missing", "rg --sort path x a missing",
	} {
		t.Run(command, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true,
				script: "echo x >a; printf 'x\\0x\\n' >binary; " + command + " >out 2>&1; echo $?; cat out"})
		})
	}
	// Even with separate stderr, the diagnostic can make earlier output
	// visible to a subsequent operand on the same command line.
	for _, command := range []string{"head -n1", "tail -n1", "cut -c1", "nl"} {
		t.Run(command, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true,
				script: "echo x >a; " + command + " a missing out >out; echo $?; cat out"})
		})
	}
}

func TestLinuxCacheMergedUtilityDiagnostics(t *testing.T) {
	for _, script := range []string{
		"sed -n p a.txt missing 2>&1",
		"sed -n p a.txt missing b.txt 2>&1 | cat",
		"sed -n p a.txt missing >&2",
		"{ sed -n p a.txt missing; echo $?; } 2>&1 | cat",
		"{ cat a.txt | sed -n p - missing; } 2>&1",
		"sed -n p a.txt missing 2>&1 | head -n1",
		"v=$(sed -n p a.txt missing 2>&1); echo \"$v\"",
		"sed -n p a.txt dir 2>&1",
		"rg --sort path alpha a.txt missing 2>&1",
		"rg --sort path alpha a.txt missing 2>&1 | cat",
		"rg --sort path alpha a.txt missing 2>&1 | head -n1",
		"grep alpha a.txt missing 2>&1 | cat",
		"find a.txt missing -print 2>&1 | cat",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script})
		})
	}
}

func TestLinuxCacheSedBlockOutput(t *testing.T) {
	for _, script := range []string{
		"sed -n p exact missing 2>&1",
		"sed -n p exact missing 2>&1 | head -n1 | wc -c",
		"sed -n p terminated missing 2>&1",
		"sed -n p prefix missing 2>&1",
		"sed -n '1,3p' exact z >z",
		"sed -n '1,3p' terminated z >z",
		"sed -n '1,3p' long >>long",
		"sed -n '1,3p' <long >>long",
		"sed -n '1,3p' exact >>exact",
		"sed -n '1,3p' terminated >>terminated",
		"sed -n '1,3p' long z >z",
		"sed -n '1,3p' long z missing 2>&1 >z",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{
				{name: "exact", data: strings.Repeat("x", 4096)},
				{name: "terminated", data: strings.Repeat("x", 4095) + "\n"},
				{name: "long", data: strings.Repeat("x", 4096) + "\n"},
				{name: "prefix", data: "x\n" + strings.Repeat("y", 8190)},
			}})
		})
	}
}

func TestLinuxCacheFindBufferedDiagnostics(t *testing.T) {
	for _, locale := range []string{"C", "C.UTF-8"} {
		for _, script := range []string{
			"echo x >a; find a missing out -size +0c -print >out; echo $?; cat out",
			"echo x >a; find a missing a -print >out 2>&1; echo $?; cat out",
			"find a.txt 'é' \"a'b\" 'x\\y' 'x\ny' 'a’b' a.txt/child '' -print >out 2>&1; echo $?; cat out",
		} {
			t.Run(locale+"/"+script, func(t *testing.T) {
				runOracle(t, oracleCase{linuxMatrix: true, prime: true, utf8: locale != "C", script: script})
			})
		}
	}
}

func TestLinuxCacheRedirectModificationOrder(t *testing.T) {
	// Check the reverse order so that equal stamps on a coarse native
	// filesystem are harmless. Closing a descriptor is not another write.
	for _, script := range []string{
		"{ echo x; touch marker; } >out; find out -newer marker",
		"{ echo x; touch marker; mv out moved; } >out; find moved -newer marker",
		"{ touch marker; echo x; find marker -newer out >&2; } >out",
		"{ touch marker; echo x; find marker -newer a.txt >&2; } >>a.txt",
		"{ echo x; touch marker; } >>a.txt; find a.txt -newer marker",
		"{ echo x; touch marker; echo y; find marker -newer out >&2; } >out",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script})
		})
	}
}

// A patch update writes the existing file, while deleting or moving a
// patch source unlinks it. Compare the equivalent native file operations.
func TestLinuxCachePatchOpenFile(t *testing.T) {
	const update = "*** Update File: ./f\n@@\n-one\n+two\n"
	const replace = "*** Delete File: f\n*** Add File: f\n+one\n"
	for _, tc := range []struct {
		name, before, patch, reference, after string
	}{
		{"append", "echo one >f; { ", update, "echo two >f", "; echo last; } >>f; cat f"},
		{"pending", "{ echo one; ", update, "echo two >f", "; echo last; } >f; cat f"},
		{"reader", "echo one >f; { ", update, "echo two >f", "; cat; } <f"},
		{"deleted reader", "echo one >f; { ", update + "*** Delete File: f\n", "echo two >f; rm f", "; cat; } <f"},
		{"recreated reader", "echo one >f; { ", update + replace + "*** Update File: f\n@@\n-one\n+three\n", "echo two >f; rm f; echo one >f; echo three >f", "; cat; cat f; } <f"},
		{"replaced before update", "echo one >f; { ", replace + update, "rm f; echo one >f; echo two >f", "; cat; } <f"},
		{"moved reader", "echo one >f; { ", update + "*** Update File: f\n*** Move to: saved\n@@\n-two\n+three\n", "echo two >f; echo three >saved; rm f", "; cat; cat saved; } <f"},
		{"multiple updates", "echo one >f; { ", update + "*** Update File: f\n@@\n-two\n+three\n*** Delete File: f\n", "echo two >f; echo three >f; rm f", "; cat; } <f"},
		{"recreate", "echo one >f; { ", update + replace, "echo two >f; rm f; echo one >f", "; echo last; } >>f; cat f"},
		{"new entry", "echo old >f; { ", replace + update, "rm f; echo one >f; echo two >f", "; echo last; } >>f; cat f"},
		{"move", "echo one >f; { ", update + "*** Update File: f\n*** Move to: saved\n", "echo two >f; cp f saved; rm f", "; echo last; } >>f; cat saved; test ! -e f"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			patch := "apply_patch '*** Begin Patch\n" + tc.patch + "*** End Patch'"
			runOracle(t, oracleCase{
				linuxMatrix: true, prime: true,
				script:    tc.before + patch + tc.after,
				reference: tc.before + tc.reference + tc.after,
			})
		})
	}
}

func TestLinuxCacheRedirectCatSameFile(t *testing.T) {
	for _, script := range []string{
		"cat a.txt >>a.txt", "cat ./a.txt >>a.txt", "cat -n ./a.txt >>a.txt",
		"cat <a.txt >>a.txt", "cat a.txt b.txt >>a.txt", "cat a.txt >a.txt",
		"cat <a.txt >a.txt", "cat dir/link >>a.txt", "cat a.txt >>a.txt 2>diag; cat diag",
		"{ cat >copy; cat; } <a.txt >>a.txt",
		"{ read first; cat; } <a.txt >>a.txt",
		"{ echo start; cat out; echo end; } >out",
		"{ echo start; cat out; } >out",
		"{ echo start >out; cat out; } >out",
		"{ echo start; mv out renamed; cat renamed; } >out",
		"{ echo start; mv out renamed; echo new >out; cat out; } >out",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script, links: true})
		})
	}
}

func TestLinuxCacheGitOpenOutput(t *testing.T) {
	for _, script := range []string{
		"{ echo first; git status --short >&2; } >>a.txt",
		"{ echo first; git diff >&2; } >>a.txt",
		"{ echo first; git add a.txt; echo second; } >>a.txt; git diff --cached; git diff",
		"{ echo first; git add -A; echo second; } >>a.txt; git status --short",
		"{ echo first; git add -A; echo second; } >a.txt; git status --short",
		"{ echo first; git add -A; echo second; } >new; git status --short",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, linuxGit: true, prime: true, script: script})
		})
	}
}

func TestLinuxCacheRedirectInput(t *testing.T) {
	for _, script := range []string{
		"echo old >f; { echo new >f; cat; } <f",
		"{ echo new >a.txt; cat; cat; } <a.txt",
		"{ head -n 1; printf '123456new\\n' >a.txt; cat; } <a.txt",
		"{ read line; echo \"$line\"; : >a.txt; cat; printf '123456more\\n' >>a.txt; cat; } <a.txt",
		"{ cat; echo more >>a.txt; cat; } <a.txt",
		"{ head -n 1 - -; echo more >>a.txt; cat; } <a.txt",
		"{ echo new >a.txt; wc; } <a.txt",
		"{ echo side >a.txt <b.txt; cat; } <a.txt",
		"{ { echo inner >a.txt; cat; } <a.txt; cat; } <a.txt",
		"{ { echo inner >a.txt; cat; } <b.txt; cat; } <a.txt",
		"f() { echo func >a.txt; }; { f; cat; } <a.txt",
		"{ echo sub >a.txt | cat; cat; } <a.txt",
		"{ result=$(echo sub >a.txt); cat; } <a.txt",
		"{ echo pipe | cat >a.txt; cat; } <a.txt",
		"{ cd dir; echo new >../a.txt; cat; } <a.txt",
		"{ echo new >a.txt; cat; } <dir/link",
		"{ : >a.txt <missing; cat; } <a.txt",
		"{ cat <a.txt >a.txt; cat; } <a.txt",
		"{ cat >a.txt <b.txt; cat; } <a.txt",
		"{ cat <b.txt <a.txt; cat; } <a.txt",
		"{ touch a.txt; echo new >a.txt; cat; } <a.txt",
		"{ rm a.txt; echo replacement >a.txt; cat; } <a.txt",
		"{ mv a.txt old; echo replacement >a.txt; cat; } <a.txt",
		"{ mv a.txt old; echo updated >old; cat; } <a.txt",
		"{ mv dir moved; echo updated >moved/a.txt; cat; } <dir/a.txt",
		"{ mv b.txt a.txt; echo replacement >a.txt; cat; } <a.txt",
		"{ cp b.txt a.txt; cat; } <a.txt",
		"{ head -n 1; cp -f b.txt a.txt; cat; } <a.txt",
		"{ sed -i 's/alpha/other/g' a.txt; echo replacement >a.txt; cat; } <a.txt",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script, links: true})
		})
	}
}
