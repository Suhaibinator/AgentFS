package shell

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"
)

func TestCompoundExpansion(t *testing.T) {
	for _, test := range []struct {
		name, script, stdout string
	}{
		{
			"substitution status and preceding assignments",
			`true; echo "a$(false)b:$?:c$(echo $?)d:$?"; A=1 B=$(echo "$A"); echo "$B"`,
			"ab:1:c1d:0\n1\n",
		},
		{
			"positional words with empty IFS",
			`show() { for arg in $@ $*; do echo "<$arg>"; done; echo "<$*>"; }
IFS=; show 'a b' '' c`,
			"<a b>\n<c>\n<a b>\n<c>\n<a bc>\n",
		},
		{
			"unquoted positional words with mixed IFS separators",
			`show() { for arg in $@ $*; do echo "<$arg>"; done; }
IFS=' :'; show ' x  ' '   : y  ' a; show x ::y`,
			"<x>\n<y>\n<a>\n<x>\n<y>\n<a>\n<x>\n<>\n<y>\n<x>\n<>\n<y>\n",
		},
		{
			"nested defaults with empty fields and quoted globs",
			`y=1; f() { printf '<%s>' "P${x:-${y:+${z:-$@}}}S"; echo; }
IFS=:; f 'a b' '' 'x:y' '*.txt' '\' ''
IFS=; f 'a b' '' 'x:y' '*.txt' '\' ''`,
			"<Pa b><><x:y><*.txt><\\><S>\n<Pa b><><x:y><*.txt><\\><S>\n",
		},
		{
			"adjacent nested groups join at their boundaries",
			`f() { printf '<%s>' "P${x:-${y:-$@}/${z:-$@}}S"; }; f a '' '*.txt' c`,
			"<Pa><><*.txt><c/a><><*.txt><cS>",
		},
		{
			"nested operand punctuation",
			`IFS=:; f() { printf '<%s>' "P${x:-${y:-a::$@:z}}S"; }; f é '' '☃' 'É'`,
			"<Pa><><é><><☃><É><zS>",
		},
		{
			"multibyte IFS inside a nested default",
			`LC_ALL=C.UTF-8; IFS=é; f() { printf '<%s>' "P${x:-${y:-$@}}S"; }; f 'aéx' '' Q 'yé'`,
			"<Pa\xc3><x><><Q><y\xc3S>",
		},
		{
			"unquoted default joins fields with spaces",
			`IFS=:; f() { printf '<%s>' P${x:-${y:-$@}}S; }; f 'a b' '' 'x:y' Q`,
			"<Pa b  x:y QS>",
		},
		{
			"quoted and unquoted globs inside one operand",
			`v=' *.txt '; f() { printf '<%s>' P${x:-"$@" $v z}S; }; f a '' '*.txt' b`,
			"<Pa><><*.txt><b><a.txt><zS>",
		},
		{
			"case patterns with expansion and quoting",
			`pattern='a\*'; case 'a*' in $pattern) echo escaped;; esac
case '.a/b' in ?a?b) echo slash;; esac
case '-' in [x"-"z]) echo hyphen;; esac
case 'a
b' in a?b) echo newline;; esac`,
			"escaped\nslash\nhyphen\nnewline\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			status, out, diagnostic := runScript(t, syntaxWorkspace(t), test.script)
			if status != 0 || out != test.stdout || diagnostic != "" {
				t.Fatalf("status %d, stdout %q, stderr %q; want status 0 and stdout %q", status, out, diagnostic, test.stdout)
			}
		})
	}
}

func TestScalarShellExpansion(t *testing.T) {
	for _, test := range []struct {
		name, script, stdout string
	}{
		{"arithmetic variable, precedence, and integer bases",
			`i=6; HEX=0x12; IFS=:; echo "$((i+1)) $((2 + 3*4)) $((($i+2)*3)) $((HEX+2#10))"`,
			"7 14 24 20\n"},
		{"arithmetic short circuit",
			`set -u; echo "$((0 && MISSING)) $((1 || (1 / 0))) $((1 ? 5 : MISSING))"`,
			"0 1 5\n"},
		{"unset and empty scalar defaults",
			`set -u; EMPTY=; VALUE=a; echo "${EMPTY-fallback}/${EMPTY:-fallback}/${MISSING-fallback}/${VALUE:-fallback}"; echo "${VALUE:+yes}/${EMPTY+yes}/${EMPTY:+yes}/${MISSING+yes}"`,
			"/fallback/fallback/a\nyes/yes//\n"},
		{"default operand quoting and length",
			`show() { for arg; do echo "<$arg>"; done; }; VALUE=café; show ${MISSING:-"a b"} ${MISSING:-a b} ${MISSING:-a\ b} "${#VALUE}"`,
			"<a b>\n<a>\n<b>\n<a b>\n<4>\n"},
		{"assignment expands operand only once",
			`echo "${NAME:=$(echo observed >>seen; echo 'x y')}"; echo "${NAME:=$(echo unintended >>seen)}"; cat seen; echo "$NAME"`,
			"x y\nx y\nobserved\nx y\n"},
		{"substring pattern operators",
			`VALUE=ab/one/two; echo "${VALUE#*/}|${VALUE##*/}|${VALUE%/*}|${VALUE%%/*}"; STAR='*'; VALUE='*abc'; echo "${VALUE#"$STAR"}"`,
			"one/two|two|ab/one|ab\nabc\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			status, out, diagnostic := runScript(t, syntaxWorkspace(t), test.script)
			if status != 0 || out != test.stdout || diagnostic != "" {
				t.Fatalf("status %d, stdout %q, stderr %q; want status 0 and stdout %q", status, out, diagnostic, test.stdout)
			}
		})
	}
}

func TestExpansionErrorsAndLimits(t *testing.T) {
	for _, test := range []struct {
		name, script, message string
	}{
		{"parameter requirement", `echo "${MISSING:?required value}"; echo unexpected > marker`, "required value"},
		{"division by zero", `echo "$((1/0))"; echo unexpected > marker`, "division by zero"},
		{"arithmetic values are data",
			`VALUE='$(echo unexpected > marker)'; echo "$((VALUE+1))"; echo unexpected > marker`,
			"VALUE requires an integer value"},
	} {
		t.Run(test.name, func(t *testing.T) {
			workspace := syntaxWorkspace(t)
			status, out, diagnostic := runScript(t, workspace, test.script)
			if status != 1 || out != "" || !strings.Contains(diagnostic, test.message) {
				t.Fatalf("status %d, stdout %q, stderr %q", status, out, diagnostic)
			}
			if _, err := workspace.Stat(t.Context(), "marker"); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("expansion produced unexpected workspace effect: %v", err)
			}
		})
	}
	engine := New()
	engine.MaxSteps = 3
	var out, diagnostic bytes.Buffer
	status, err := engine.Run(t.Context(), syntaxWorkspace(t), `echo "$((1+2+3))"`, &out, &diagnostic)
	if status != 1 || !errors.Is(err, ErrExecutionLimit) || out.Len() > 0 {
		t.Fatalf("expected shared step limit, got status %d, error %v, stdout %q", status, err, &out)
	}
}

func TestPositionalOperandExpansionLimit(t *testing.T) {
	workspace := syntaxWorkspace(t)
	workspace.State.Env["v"] = strings.Repeat("a", maxExpansionBytes/2)
	status, _, diagnostic := runScript(t, workspace, `f() { IFS=:; : ${x:-$v:$@}; }; f b`)
	if status != 0 || diagnostic != "" {
		t.Fatalf("operand counted twice: status %d, stderr %q", status, diagnostic)
	}
	status, _, diagnostic = runScript(t, workspace, `f() { IFS=:; : ${x:-$v:$@}$v; }; f b`)
	if status == 0 || !strings.Contains(diagnostic, "shell expansion exceeds") {
		t.Fatalf("missing cumulative limit: status %d, stderr %q", status, diagnostic)
	}
	status, _, diagnostic = runScript(t, workspace, `f() { : "${x:-${y:-$@}}"; }; f a "$v" b`)
	if status != 0 || diagnostic != "" {
		t.Fatalf("nested operand counted twice: status %d, stderr %q", status, diagnostic)
	}
	status, _, diagnostic = runScript(t, workspace, `f() { : "${x:-${y:-$@}}$v"; }; f a "$v" b`)
	if status == 0 || !strings.Contains(diagnostic, "shell expansion exceeds") {
		t.Fatalf("missing cumulative limit for nested operand: status %d, stderr %q", status, diagnostic)
	}
}

func TestPositionalOperandCancellation(t *testing.T) {
	pipelines, err := parse(`: "${x:-$@$(true)}"`)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	e := expansion{
		fs:          syntaxWorkspace(t),
		positionals: make([]string, 8192),
		substitute: func(context.Context, []pipeline, int, map[string]string) (string, int, error) {
			// Cancel after the arguments have been split, just before
			// their fields are merged into the outer word.
			cancel()
			return "", 0, nil
		},
	}
	if _, err := e.fields(ctx, pipelines[0].commands[0].words[1], true); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
}
