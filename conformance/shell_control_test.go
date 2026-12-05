//go:build darwin || linux

package conformance

import "testing"

func TestShellControlFlow(t *testing.T) {
	for _, tt := range []struct{ name, script string }{
		{"for expanded words", `for file in *.txt "two words"; do cat "$file" >>out; done; cat out`},
		{"for headers across lines", `for item in one two
do
  echo "$item"
done`},
		{"zero iterations and false condition status", `for item in; do echo skipped >out; done; echo $?; while false; do echo skipped >out; done; echo $?`},
		{"while and until with errexit", `set -e
while grep -q alpha a.txt; do echo replaced >a.txt; done
until grep -q replaced b.txt; do cat a.txt >b.txt; done
cat b.txt`},
		{"multilevel break and continue", `for outer in one two three; do
  for inner in first second; do
    case $outer in
      one) echo "$outer/$inner" >>out; continue 2;;
      two) echo "$outer/$inner" >>out; break 2;;
    esac
  done
  echo skipped >>out
done
cat out`},
		{"if elif and else with errexit", `set -e
if false; then
  echo skipped >out
elif grep -q alpha a.txt; then
  echo selected >out
else
  echo skipped >out
fi
if false; then echo skipped >>out; else echo fallback >>out; fi
cat out`},
		{"compound commands with redirection and pipeline", `if true; then for x in beta alpha; do echo "$x"; done; fi | sort >out; cat out`},
		{"loop control is local to a pipeline stage or substitution", `for x in one two; do
  { break; echo skipped; } | cat
  captured=$(continue; echo skipped)
  echo "$x/$captured"
done`},
		{"case first match and optional parenthesis", `case 'dir/.hidden' in (dir/*|other) echo first >out;; (*) echo skipped >out;; esac; cat out`},
		{"case quoted wildcard and character class", `AFS_PATTERN='*'
case 'a4' in "$AFS_PATTERN") echo skipped;; a[[:digit:]]) echo class;; esac
case '*' in "$AFS_PATTERN") echo literal;; esac
case '.a/b' in $AFS_PATTERN) echo wildcard;; esac`},
		{"case empty arm and no match", `case a in (a);; esac; echo $?; case b in (a) echo skipped;; esac; echo $?`},
		{"case last arm without separator", `case word in word) echo match; esac`},
		{"case subject is a single string", `AFS_WORD='  one two '; case $AFS_WORD in '  one two ') echo match;; esac`},
		{"case body observes errexit", `set -e; case x in x) false; echo skipped >out;; esac; echo skipped`},
		{"quoted grammar words are operands", `for word in 'done' "in" do; do echo "$word"; done; case 'esac' in "esac") echo selected;; esac`},
	} {
		t.Run(tt.name, func(t *testing.T) { compareStatus(t, tt.script) })
	}
}

func TestShellFunctions(t *testing.T) {
	for _, tt := range []struct{ name, script string }{
		{"positional arguments and nested frame", `inner() { echo "inner:$#/$1"; }
outer() { echo "outer:$#/$1/${10}"; inner child; echo "outer:$#/$1/${10}"; }
outer 'one two' 2 3 4 5 6 7 8 9 ten; echo "top:$#"`},
		{"quoted at with affixes and empty arguments", `inspect() { for arg in "$@"; do echo "<$arg>"; done; }
outer() { inspect prefix"$@"suffix; inspect "$@"; }
outer '' 'one two' ''; outer`},
		{"implicit for list and quoted star", `show() { IFS=:; for arg; do echo "<$arg>"; done; echo "$*"; }
show one 'two words' ''`},
		{"return status", `check() { return 7; echo skipped >out; }; check`},
		{"return last status", `check() { false; return; echo skipped >out; }; check`},
		{"function called as a condition", `set -e; check() { false; echo reached >out; }; if check; then cat out; fi`},
		{"definition redirects expand at call time", `AFS_NAME=unopened; show() { echo "$1"; } >"$AFS_NAME"; AFS_NAME=out; show first; AFS_NAME=other; show second; cat out other`},
		{"function observes and changes shell state", `AFS_WORD=parent; show() { echo "$AFS_WORD"; cd dir; AFS_VISIBLE=yes; }; AFS_WORD=temporary show; echo "$AFS_VISIBLE"; pwd`},
		{"function definitions inside pipeline are isolated", `show() { echo parent; }; { show() { echo child; }; show; } | cat; show`},
		{"function uses caller input", `show() { head -n 1; cat; }; show <a.txt`},
	} {
		t.Run(tt.name, func(t *testing.T) { compareStatus(t, tt.script) })
	}
}

func TestShellFunctionSnapshot(t *testing.T) {
	runOracle(t, oracleCase{exactStatus: true, calls: []string{
		`cat <<UNRELATED >other; show() { cat; cat <<INNER; } <<OUTER; echo defined
unrelated
UNRELATED
inside $1
INNER
redirected $1
OUTER`,
		`show first >one; show 'second value' >two`,
		`cat other one two`,
	}})
}

func TestShellCommandSubstitution(t *testing.T) {
	for _, tt := range []struct{ name, script string }{
		{"nested quotes and literal parentheses", `echo "before:$(echo "outer $(echo 'inner ) (')"):after"`},
		{"standalone comment inside nested command", `echo "$(echo first # ignored )
echo second)"`},
		{"trailing newlines and blank capture", `echo "<$(echo one; echo; echo)>"; echo "before$(echo)after"`},
		{"field splitting and pathname expansion", `IFS=:; cat $(echo 'a.txt:dir/*.txt') >out; cat out; echo "$(echo 'a.txt:dir/*.txt')"`},
		{"stderr is separate from captured stdout", `{ captured=$(echo diagnostic >&2; echo stdout); echo "$captured"; } 2>errors; cat errors`},
		{"shared files and isolated shell state", `AFS_WORD=parent; show() { echo parent; }; echo "$(cd dir; AFS_WORD=child; show() { echo child; }; show; echo "$AFS_WORD" >written; pwd)"; show; echo "$AFS_WORD"; pwd; cat dir/written`},
		{"substitution does not exit the parent shell", `echo "$(echo before; exit 7; echo skipped >out)"; echo survived`},
		{"assignment uses last substitution status", `AFS_FIRST=$(false) AFS_LAST=$(true); echo "first=$?"; AFS_FIRST=$(true) AFS_LAST=$(false); echo "last=$?"; echo "$(false)"; echo "command=$?"`},
		{"assignment propagates errexit", `set -e; AFS_WORD=$(false); echo skipped >out`},
		{"substitutions in both heredoc quoting modes", `cat <<FIRST
first $(echo "$(echo nested)")
FIRST
cat <<'SECOND'
second $(echo should remain literal)
SECOND`},
		{"here document inside substitution", `echo "$(cat <<BODY
inner $(echo expanded)
BODY
)"`},
		{"substitution resolves redirection paths", `echo green >"$(echo 'out file')"; cat <"$(echo 'out file')"`},
		{"case inside substitution", `echo "$(case x in (x) echo matched;; esac)"`},
		{"skipped branch performs no substitution effects", `true || echo "$(echo skipped >out)"; false && cat <<BODY
$(echo skipped >other)
BODY
echo reached`},
		{"substitution data is never reparsed", `echo $(echo 'echo data; mkdir escaped')`},
	} {
		t.Run(tt.name, func(t *testing.T) { compareStatus(t, tt.script) })
	}
}
