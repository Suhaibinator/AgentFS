//go:build darwin || linux

package conformance

import "testing"

// Round 2 shell syntax cases. Each reference result was checked with macOS
// /bin/sh and Debian dash.
func TestAdversarialShellSyntaxRound2(t *testing.T) {
	// These cases follow bash rather than the POSIX sh reference.
	bashCases := map[string]bool{"braces_in_assignment": true, "braces_in_export_assignment": true}
	for _, tc := range []struct{ name, script string }{
		// Braces without a comma or range are literal in every sh, so they
		// are not brace expansion and must not be rejected as one.
		{"literal_braces", `echo {a} a{} {} {a}b`},
		{"literal_braces_in_find_style_argument", `echo x{}y '{}'`},
		// Assignment values never undergo brace expansion, but bash
		// brace-expands export's operands as ordinary words, so the last
		// word wins (bash 3.2 and 5.2 agree; dash keeps them literal).
		{"braces_in_assignment", `X={a,b} Y={c}; echo "$X $Y"`},
		{"braces_in_export_assignment", `export X={a,b}; echo "$X"`},
		// export arguments are assignments: a tilde after = or : expands.
		{"tilde_in_export_assignment", `HOME=/h; export X=~ Y=a:~ Z=~/q; echo "$X $Y $Z"`},
		{"tilde_after_colon_in_assignment", `HOME=/h; X=a:~/b:~; echo "$X"`},
		// cd without an operand changes to $HOME.
		{"cd_without_operand_uses_home", `HOME=dir; cd; pwd`},
		{"cd_without_operand_uses_home_variable", `HOME=dir/sub; X=1; cd && pwd`},
		// Assignments before a special builtin such as export or set persist
		// in the shell, and export's own operands are never discarded.
		{"export_operand_survives_prefix_assignment", `X=1 export Y=2; echo "[$Y]"`},
		{"prefix_assignment_before_export_persists", `X=1 export Y=2; echo "[$X][$Y]"`},
		{"prefix_assignment_of_exported_name", `X=a; X=b export X; echo "$X"`},
		{"prefix_assignment_before_set", `X=1 set -e; echo "[$X]"`},
		// Commands in a group share the redirected input's file offset, so
		// each sees the input the previous one left unread.
		{"group_shares_input_offset", `{ head -n 1; cat; } < a.txt`},
		{"group_two_heads_share_offset", `{ head -n 1; head -n 1; } < a.txt`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runOracle(t, oracleCase{script: tc.script, exactStatus: true, bash: bashCases[tc.name]})
		})
	}
}

// Passing guards for round 2 shell syntax.
func TestAdversarialShellGuardsRound2(t *testing.T) {
	for _, script := range []string{
		`echo dir/.*`,
		"cat <<EOF\n[$1][$#]\nEOF",
		`echo "cost: $5"`,
		`echo { } a{ }b`,
		`echo '{a,b}' "{a,b}" \{a,b\}`,
		`echo a\;b a\|b a\&b a\ b`,
		`echo \{a,b\} \~ a\~`,
		`'if' true; echo $?`,
		`X=if; echo $X`,
		`X=done Y=}; echo $X$Y`,
		`echo if then fi`,
		`echo done; echo function`,
		`echo a#b #c`,
		`X=1 Y=$X; echo "[$Y]"`,
		`X=1 cd dir; echo "[$X]"; pwd`,
		`X=1 echo a; echo "[$X]"`,
		`X=1 cd missing 2>/dev/null; echo "[$X]"; pwd`,
		`export X=1 Y=$X; echo "[$Y]"`,
		`export X=1 | true; echo "[$X]"`,
		`echo a 1>>out; echo b 1>>out; cat out`,
		`echo a 2>out 1>&2; cat out`,
		`cat 0<a.txt 1>out; cat out`,
		`echo $$ $$ | sed 's/[0-9][0-9]*/N/g'`,
		"cat <<EOF | sed 's/[0-9][0-9]*/N/'\n$$\nEOF",
		`ls -d .*`,
		`echo .*/ .h* */.*`,
		`HOME=.; cat ~/a.txt`,
		`HOME=dir; cd ~/sub && pwd`,
		`echo ${1}x "${#}" "${@}" "${*}"`,
		`cd dir; cd -; echo "$OLDPWD"`,
		`set -e; { false; } > out; echo no`,
		`set -e; echo a | { cat >/dev/null; false; } | true; echo yes`,
		`set -e; X=1 false; echo no`,
		`set -e; cat missing 2>/dev/null || echo handled; echo yes`,
		`export X; X=5; echo $X`,
		`export -- X=1; echo $X`,
		`X=" a  b "; echo [$X]`,
		`X='*.txt'; echo $X "$X"`,
		`IFS=:; X=a:b::c; echo $X`,
		`IFS=:; X=:a:; echo [$X]`,
		`IFS=' :'; X='a : b'; echo $X`,
		`echo .[!.]* [.]* \.*`,
		`echo ./*.txt dir*/ dir//a*`,
		`cd dir && echo ../*.txt`,
		`echo [a dir[/]a.txt missing/* a.txt/*`,
		`X='[ab]'; echo $X.txt "$X".txt`,
		`nosuchcmd 2>/dev/null; echo $?`,
		`nosuchcmd | wc -l | sed 's/ //g'; echo $?`,
		`echo a >&2 2>/dev/null`,
		`cat a.txt > a.txt; cat a.txt`,
		`sort a.txt > a.txt; cat a.txt`,
		`cat < a.txt > a.txt; cat a.txt`,
		`echo a >out >out2; cat out out2`,
		`{ cd dir; } | true; pwd`,
		`{ cd dir; }; pwd`,
		`set -e; { false; echo yes; } || echo z`,
		`{ exit 3; } | true; echo $?`,
		`set -e | true; false; echo yes`,
		`{echo a;}; echo $?`,
		`{ X=1; }; echo $X`,
		"{ cat; } <<EOF\nx\nEOF",
		`cat a.txt | { head -n 1; cat; }`,
		`exit 0 | false; echo $?`,
		`false; exit`,
		`exit 256`,
		`set -e; false || true; echo ok`,
		`set -e; false && true; echo ok`,
		`set -e; false || false; echo no`,
		`set -e; true && false; echo no`,
		`set -e; true | false; echo no`,
		`set -e; nosuch 2>/dev/null; echo no`,
		`set -e; set +e; false; echo ok`,
		`set -e; true; false || true; false && true; echo yes`,
	} {
		t.Run(script, func(t *testing.T) { compareStatus(t, script) })
	}
}
