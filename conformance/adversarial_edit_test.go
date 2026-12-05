//go:build darwin || linux

package conformance

import "testing"

// /dev/null reads as an empty file and discards writes, so cp can copy from
// it (a common way to create or truncate a file) and to it.
func TestAdversarialCopyDevNull(t *testing.T) {
	for _, tc := range []struct{ name, script string }{
		{"copy_from_dev_null_creates_empty_file", `cp /dev/null x; wc -c < x | sed 's/ //g'`},
		{"copy_from_dev_null_truncates", `cp /dev/null a.txt; wc -c < a.txt | sed 's/ //g'`},
		{"copy_to_dev_null", `cp a.txt /dev/null; echo $?`},
	} {
		t.Run(tc.name, func(t *testing.T) { knownGap(t); compareStatus(t, tc.script) })
	}
}

// Passing guards for cp, mv, rm and mkdir edge cases.
func TestAdversarialEditGuardsRound2(t *testing.T) {
	for _, script := range []string{
		`cat /dev/null > a.txt; wc -c < a.txt | sed 's/ //g'`,
		`mkdir dir; echo $?`,
		`mkdir -p a.txt; echo $?`,
		`mkdir -p dir/../new; ls -d new`,
		`mkdir new/; ls -d new`,
		`mkdir -p new//x/; find new`,
		`mkdir -p dir; echo $?`,
		`mkdir -p dir/a.txt/x; echo $?`,
		`mkdir -p ''; echo $?`,
		`rm -r dir/sub/..; echo $?`,
		`rm -rf .; echo $?`,
		`rm -rf dir/.; echo $?`,
		`rm -f; echo $?`,
		`rm dir/; echo $?`,
		`rm a.txt/; echo $?`,
		`rm -r dir/sub/; ls dir`,
		`rm -r emptydir/ ; ls`,
		`rm -r emptydir dir/sub; ls dir`,
		`rm ''; echo $?`,
		`cp a.txt a.txt; echo $?`,
		`cp a.txt ./a.txt; echo $?`,
		`cp a.txt newname/; echo $?`,
		`cp a.txt ''; echo $?`,
		`cp -r dir/ new; find new | sort`,
		`cp -r dir emptydir; find emptydir | sort`,
		`cp -r dir/sub dir; echo $?`,
		`cp -r dir/sub/ newsub; ls`,
		`cp -R dir dir2 && cp -R dir dir2 && find dir2 | sort`,
		`cp -r dir newdir/sub; echo $?`,
		`cp -r emptydir a.txt; echo $?`,
		`cp -f a.txt b.txt; cat b.txt`,
		`cp -rf dir d2; find d2 | sort`,
		`cp a.txt b.txt emptydir; ls emptydir`,
		`cp a.txt b.txt dir/sub/missing; echo $?`,
		`cp dir x; echo $?`,
		`cp -r a.txt c; cat c`,
		`cp emptydir/ x; echo $?`,
		`cp .hidden dir; ls -A dir`,
		`mv dir dir/sub; echo $?`,
		`mv dir emptydir; find emptydir | sort`,
		`mkdir -p x/dir/sub; mv dir x; echo $?`,
		`mkdir -p x/dir; mv dir x; find x | sort`,
		`mkdir emptydir/a.txt; mv a.txt emptydir; echo $?`,
		`mv a.txt b.txt emptydir; ls emptydir`,
		`mv dir/sub .; ls`,
		`mv . x; echo $?`,
		`mv emptydir/ x; ls`,
		`mv a.txt/ x; echo $?`,
		`mv dir dir2/; echo $?`,
		`mv a.txt b.txt/; echo $?`,
		`mv a.txt dir/sub/../../b.txt; cat b.txt`,
		`mv .hidden dir/; ls -A . dir`,
		`mv emptydir a.txt; echo $?`,
		`mv emptydir dir/sub; ls dir/sub`,
		`mv dir/sub dir/sub2/; ls dir`,
		`mv dir/a.txt dir/sub/; find dir | sort`,
	} {
		t.Run(script, func(t *testing.T) { compareStatus(t, script) })
	}
}
