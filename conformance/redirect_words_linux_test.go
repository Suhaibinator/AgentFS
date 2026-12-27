package conformance

import "testing"

// Reading a directory fails even though the redirect itself succeeded.
// Tools have different policies for subsequent operands and empty counts.
func TestLinuxCacheDirectoryInput(t *testing.T) {
	for _, script := range []string{
		"old=value; read -r old <dir; echo \"$?/$old\"",
		"{ read line; cat; echo done; } <dir",
		"cat -n <dir", "cat - b.txt - <dir", "cat <dir | wc -c",
		"cut -f 1 <dir", "nl - - <dir",
		"head <dir", "head -n 0 <dir", "head -n 1 - b.txt <dir",
		"tail <dir", "tail -n 0 <dir", "tail -n +1 - b.txt <dir",
		"wc <dir", "wc -c <dir", "wc -l - <dir", "wc - a.txt <dir",
		"wc - dir <dir", "wc - - <dir",
		"sort <dir", "uniq <dir", "sort a.txt <dir", "uniq a.txt <dir",
		"tee <dir", "tee log <dir", "gofmt <dir",
		"xargs echo fixed <dir", "xargs -r echo fixed <dir", "xargs -I% echo % <dir",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}

// Bash applies field splitting and filename expansion to redirect words.
// The portable /bin/sh comparisons quote paths that must stay literal.
func TestLinuxCacheBashRedirectWords(t *testing.T) {
	for _, script := range []string{
		`AFS_PATH='two words'; cat <$AFS_PATH`,
		`REDIRECT='two words'; echo literal >$REDIRECT; cat <$REDIRECT`,
		`echo literal >'*.txt'; cat <*.txt`,
		`AFS_LOG='two words'; grep '^alpha' a.txt | sort | uniq >$AFS_LOG && echo done >>$AFS_LOG; cat <"$AFS_LOG"`,
		"AFS_LOG='two words'; AFS_WORD='one   two'; cat <<BODY >$AFS_LOG\n$AFS_WORD\nBODY\ncat <\"$AFS_LOG\"",
		`v=; export x=ok >$v; echo "$?/$x"`,
		`v=; export x=ok >"$v"; echo "$?/$x"`,
		`v='a b'; x=temporary export x=ok >$v; echo "$?/$x"`,
		`export X=ok <dir; echo "$?/$X"`,
		`v=old; v=new <./dir/; echo "$?/$v"`,
		`echo hello <dir >log; cat log`,
		`true <dir && echo success`,
		`cat <dir <b.txt`,
		`export X=ok <dir <missing; echo "$?/$X"`,
		`{ echo yes; cat a.txt; } <dir`,
		`export X=ok >a.txt/; echo "$?/$X"`,
		`export X=ok >>missing/; echo "$?/$X"`,
		`export X=ok >missing/child/; echo "$?/$X"`,
		`export X=ok >missing/.; echo "$?/$X"`,
		`export X=ok >dir/new/.; echo "$?/$X"`,
		`export X=ok >>a.txt/child/../ghost; echo "$?/$X"`,
		`export X=ok >a.txt/child/; echo "$?/$X"`,
		`export X=ok >/dev/null/; echo "$?/$X"`,
		`export X=ok >/dev/null/.; echo "$?/$X"`,
		`echo data | tee a.txt/child/ dir/new/ saved; cat saved`,
		`v='a b'; x=ok >$v; echo "$?/$x"`,
		`v=old; v='a b' >$v; echo "$?/$v"`,
		`v=old; v='a b' echo ok >$v; echo "$?/$v"; cat old`,
		`v='a b'; export x=ok 2>diag >$v; echo "$?/$x"; cat diag`,
		`v='a b'; echo ok >earlier >$v 2>later; echo "$?"`,
		`v='a b'; echo wrong >$v >$(touch later; echo ok); test ! -e later`,
		`v='a b'; echo wrong >$(touch first; echo early) >$v; test -e first`,
		`v='a b'; export x=${y:=before} >$v; echo "$?/$x/$y"`,
		`true >${v:=a b}; echo "$?/$v"`,
		`v=' ./a.txt '; cat <$v`,
		`v='a b'; echo ok >"pre"${v}post`,
		`echo ok >${missing:-a b}`,
		`echo ok >${missing:-"a b"}; cat 'a b'`,
		`set --; echo ok >"$@"`,
		`f() { echo ok >"$@"; }; f a b`,
		`f() { echo ok >"$@"; }; f 'a b'; cat 'a b'`,
		`echo ok >$(echo a b)`,
		`echo ok >$(  echo   a   b; )`,
		`echo ok >$(echo a b|cat)`,
		`echo bad >$(echo mark >marker; echo a b); cat marker`,
		`echo ok >$(echo a b 2>/dev/null)`,
		"v='a b'; echo wrong >pre\\\n${v}post",
		"v='a b'; echo wrong >pre'\\\n'${v}post",
		`echo ok >"$(echo a b)"; cat 'a b'`,
		`echo ok >*.txt`,
		`echo ok >a*.txt; cat a.txt`,
		`echo ok >missing*.out; cat <missing*.out`,
		`v='*.txt'; echo ok >>$v`,
		`v='*.txt'; echo ok >"$v"; cat <"$v"`,
		`v='a:b'; IFS=:; echo ok >$v`,
		`v='a:b'; IFS=: echo ok >$v; cat a:b`,
		`set -e; v='a b'; export x=ok >$v; echo unreachable`,
		`f() { echo output >$1; }; f 'two words'`,
		"v='a b';\necho ok >$v",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}
