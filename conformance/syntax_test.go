//go:build darwin || linux

package conformance

import (
	"fmt"
	"testing"
)

// The scripts are fixed and use only shipped commands. Command substitution,
// compound commands, background jobs, and host-specific shell features are
// outside the syntax covered by this suite.
func TestShellSyntax(t *testing.T) {
	tests := []struct {
		name, script string
	}{
		{"quoted words", "echo pre'one two'\"three\"post; echo \"x # y\" 'x | y'"},
		{"empty quoted field", "echo left '' right; echo left \"${AFS_UNSET}\" right"},
		{"empty unquoted field", "echo left $AFS_UNSET right; echo left pre${AFS_UNSET}post right"},
		{"escaped space and operator", "echo pre\\ post a\\|b a\\&b"},
		{"escaped variable", "AFS_WORD=visible; echo \\$AFS_WORD \"\\$AFS_WORD\" '$AFS_WORD'"},
		{"comments", "echo one#two # ignore\necho three"},
		{"continued word", "echo con\\\ntinued\necho \"dou\\\nble\""},
		{"continued pipeline", "echo data |\n  # comment\n cat"},
		{"continued condition", "true &&\n  # comment\n echo data"},
		{"adjacent operators", "true&&echo one|cat;false||echo two"},
		{"separators", "\n echo first;\n\n echo second\n"},
		{"pipeline status", "false | true; echo $?; true | false; echo ${?}"},
		{"prior status in first stage", "false; echo $? | cat; echo $?"},
		{"skipped branches", "false && echo skipped | cat; true || echo skipped; echo seen"},
		{"condition chains", "true || false && echo left; false && true || echo right"},
		{"pipeline directory scope", "cd dir | cat; cat a.txt"},
		{"pipeline assignment scope", "AFS_WORD=old; AFS_WORD=new | cat; echo \"$AFS_WORD\""},
		{"assignment arguments use prior value", "AFS_WORD=old; AFS_WORD=new echo \"$AFS_WORD\"; echo \"$AFS_WORD\""},
		{"assignment list expansion", "AFS_FIRST=one AFS_SECOND=$AFS_FIRST; echo \"$AFS_FIRST/$AFS_SECOND\""},
		{"assignment with status", "false; AFS_CODE=$?; echo \"$AFS_CODE/$?\""},
		{"assignment spaces", "AFS_WORD='one   two'; echo \"$AFS_WORD\"; echo $AFS_WORD"},
		{"assignment no globbing", "AFS_WORD=*.txt; echo \"$AFS_WORD\"; echo $AFS_WORD"},
		{"variable affixes", "AFS_WORD=' one two '; echo pre${AFS_WORD}post"},
		{"variable quoted affixes", "AFS_WORD=' one two '; echo pre\"${AFS_WORD}\"post"},
		{"ifs separators", "IFS=:; AFS_WORD=one:two; echo $AFS_WORD"},
		{"empty ifs", "IFS=; AFS_WORD='one   two'; echo $AFS_WORD"},
		{"ifs empty fields", "IFS=:; AFS_WORD=:one::two:; echo left $AFS_WORD right"},
		{"glob literal dot", "echo *.txt .h*; echo \\*.txt '*.txt'"},
		{"glob with bracket range", "echo [a-b].txt [!a].txt [a-z].txt"},
		{"glob with character class", "echo [[:alpha:]].txt"},
		{"glob with repeated path separator", "echo dir//*.txt"},
		{"glob with trailing slash", "echo d*/"},
		{"glob through nonmatching component", "echo */sub/*"},
		{"glob keeps unmatched patterns", "echo *-missing ?.missing [a-c].missing"},
		{"glob includes spaced name", "cat two*"},
		{"input redirection", "cat <a.txt"},
		{"redirect only", ">out; cat out"},
		{"output append", "echo one >out; echo two >>out; cat out"},
		{"redirect before command", ">out echo text; cat out"},
		{"overridden output creates both files", "echo text >out >other; cat out other"},
		{"overridden input", "cat <a.txt <b.txt"},
		{"input overrides pipeline", "echo piped | cat <a.txt"},
		{"output overrides pipeline", "echo data >out | cat; cat out"},
		{"redirect unquoted spaced expansion", "AFS_PATH='two words'; cat <$AFS_PATH"},
		{"redirect quoted spaced expansion", "AFS_PATH='two words'; cat <\"$AFS_PATH\""},
		{"redirect literal wildcard path", "echo here >'*.out'; cat <*.out"},
		{"output truncates already open input", "cat <a.txt >a.txt; cat a.txt"},
		{"append to already open input", "head -n 1 <a.txt >>a.txt; cat a.txt"},
		{"stderr redirects create files", "true 2>errors; true 2>>errors; cat errors"},
		{"unquoted heredoc", "AFS_WORD='first   last'; cat <<END\n$AFS_WORD\nEND\n"},
		{"quoted heredoc", "cat <<'END'\n$AFS_WORD\nEND\n"},
		{"partly quoted heredoc delimiter", "cat <<E\"N\"D\n$AFS_WORD\nEND\n"},
		{"escaped heredoc delimiter", "cat <<\\END\n$AFS_WORD\nEND\n"},
		{"heredoc literal expansion delimiter", "AFS_END=END; cat <<$AFS_END\nvalue=$AFS_END\n$AFS_END\n"},
		{"heredoc tab trimming", "cat <<-END\n\tone\n \ttwo\n\tEND\n"},
		{"heredoc escape rules", "AFS_WORD=content; cat <<END\n\\$AFS_WORD \"$AFS_WORD\" \\q\ncon\\\ntinued\nEND\n"},
		{"multiple heredocs", "cat <<FIRST <<SECOND\nfirst\nFIRST\nsecond\nSECOND\n"},
		{"heredoc in pipeline", "cat <<END | head -n 1\none\ntwo\nEND\n"},
		{"heredoc and condition", "cat <<END && echo after\nbody\nEND\n"},
		{"heredoc overridden by input", "cat <<END <b.txt\nbody\nEND\n"},
		{"input overridden by heredoc", "cat <b.txt <<END\nbody\nEND\n"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			compare(t, test.script)
		})
	}
}

// Both lists are closed over reviewed syntax and words. This checks short
// combinations without deriving runnable scripts from filesystem input.
func TestShellConditionCombinations(t *testing.T) {
	for _, left := range []string{"true", "false", "false | true", "true | false"} {
		for _, connector := range []string{"&&", "||", ";", "\n"} {
			for _, right := range []string{"echo joined", "false", "true | false"} {
				script := left + connector + right + "\necho \"status=$?\""
				t.Run(fmt.Sprintf("%q", script), func(t *testing.T) {
					compare(t, script)
				})
			}
		}
	}
}

func TestShellSyntaxBoundaries(t *testing.T) {
	tests := []struct {
		name, script string
	}{
		{"carriage return in word", "echo start\rmiddle"},
		{"carriage return before newline", "echo end\r\necho next"},
		{"comment after continued whitespace", "echo before \\\n# comment\necho after"},
		{"hash in continued word", "echo before\\\n#after"},
		{"quote closed before double ampersand", "echo 'a'&&echo 'b'"},
		{"glob through literal period", "echo dir/./*.txt"},
		{"glob through existing parent", "echo dir/sub/../*.txt"},
		{"glob through missing parent", "echo dir/missing/../*.txt"},
		{"triple path separators", "echo dir///*.txt"},
		{"dot must be literal at start of glob", "echo [.]h* \\.h*"},
		{"bracket class can contain initial closing bracket", "echo literal >']'; echo []]"},
		{"mixed ifs separators", "IFS=' :'; AFS_WORD=' :one : :two: '; echo first $AFS_WORD last"},
		{"ifs unaffected by literal text", "IFS=:; AFS_WORD=one:two; echo pre:post $AFS_WORD"},
		{"ifs with adjacent expansions", "IFS=:; AFS_FIRST='first:'; AFS_SECOND=':last'; echo left ${AFS_FIRST}$AFS_SECOND right"},
		{"quoted empty forces a field before ifs", "IFS=:; AFS_WORD=:value; echo left \"\"$AFS_WORD right"},
		{"output redirection keeps earlier file effect", "echo old >out; cat >out <missing || echo recovered; cat out"},
		{"input redirection failure skips later output", "echo old >out; cat <missing >out || echo recovered; cat out"},
		{"noninteractive redirect does not expand globs", "echo literal >'*.txt'; cat <*.txt"},
		{"redirect word expands before temporary environment", "AFS_PATH=a.txt; AFS_PATH=b.txt cat <$AFS_PATH"},
		{"heredoc delimiter can contain literal braces", "AFS_END=END; cat <<${AFS_END}\nvalue=$AFS_END\n${AFS_END}\n"},
		{"quoted heredoc keeps leading tab when no dash", "cat <<'END'\n\t$AFS_UNSET\nEND\n"},
		{"quoted dash heredoc removes tabs", "cat <<-'END'\n\t$AFS_UNSET\n\tEND\n"},
		{"heredoc expander sees previous status", "false; cat <<END\nstatus=$?\nEND\n"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			compare(t, test.script)
		})
	}
}

func TestShellSyntaxWorkflows(t *testing.T) {
	tests := []struct {
		name, script string
	}{
		{"search sorted data and append summary", "AFS_LOG='two words'; grep '^alpha' a.txt | sort | uniq >$AFS_LOG && echo done >>$AFS_LOG; cat <\"$AFS_LOG\""},
		{"search alternate on failure", "grep '^missing' a.txt >out || grep '^beta' a.txt >out; head -n 1 <out"},
		{"write from one directory and read from another", "cd dir && cat a.txt | head -n 1 >out; cd sub && cat ../out"},
		{"pipeline cd does not affect relative redirection", "cd dir | cat >out; cat a.txt out"},
		{"pipeline sees file in stage directory", "cd dir && cat a.txt | head -n 1 >out; cat out"},
		{"assignment-only command with input", "AFS_PATH=a.txt <b.txt; cat <$AFS_PATH"},
		{"assignment remains local to pipeline", "AFS_LOG=out; AFS_LOG=other true | cat >$AFS_LOG; echo $AFS_LOG"},
		{"assignment before shell word splitting", "IFS=:; AFS_INPUTS=a.txt:b.txt; IFS= cat $AFS_INPUTS"},
		{"filename expansion after field splitting", "IFS=:; AFS_INPUTS='[a-b].txt:dir/*.txt'; cat $AFS_INPUTS"},
		{"empty expansion can leave a redirect-only command", "echo old >out; $AFS_UNSET >out && cat out"},
		{"here-document body assigned to spaced redirect", "AFS_LOG='two words'; AFS_WORD='one   two'; cat <<BODY >$AFS_LOG\n$AFS_WORD\nBODY\ncat <\"$AFS_LOG\""},
		{"condition skips its here-document and output", "false && cat <<BODY >out\nbody\nBODY\necho recovered"},
		{"multiple pipeline stages with here-documents", "cat <<LEFT | cat <<RIGHT | head -n 1\nleft\nLEFT\nright\nRIGHT\n"},
		{"read after output truncation", "cat >a.txt <a.txt; cat a.txt"},
		{"same file through relative spelling", "cd dir && cat <./a.txt >sub/../a.txt; cat a.txt"},
		{"reuse an aliased output after append", "echo one >out; echo two >>./out >out; cat out"},
		{"stderr redirection to isolated file", "cat missing 2>errors || grep -q missing errors && echo diagnosed; rm errors"},
		{"earlier stderr redirect traps later input error", "cat 2>errors <missing || grep -q missing errors && echo diagnosed; rm errors"},
		{"write through quoted glob data", "AFS_NAME='two words'; echo data >\"$AFS_NAME\"; AFS_FILES='two*'; cat $AFS_FILES"},
		{"bracket glob leaves literal bracket when escaped", "echo right >']'; echo left >'['; cat \\] '['"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			compare(t, test.script)
		})
	}
}
