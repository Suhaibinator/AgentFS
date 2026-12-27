package shell

import (
	"bytes"
	"context"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/vfs"
)

func TestTranslatePOSIX(t *testing.T) {
	for _, tc := range []struct {
		pattern  string
		extended bool
		match    []string
		reject   []string
	}{
		// Backslash is an ordinary member of a bracket expression.
		{pattern: `[\.]`, match: []string{`a\b`, "."}, reject: []string{"x"}},
		{pattern: `[\d]`, match: []string{"d", `\`}, reject: []string{"1"}},
		{pattern: `[\]`, match: []string{`\`}, reject: []string{"]"}},
		{pattern: `[]a]`, match: []string{"]", "a"}, reject: []string{"b"}},
		{pattern: `[^]a]`, match: []string{"b"}, reject: []string{"]", "a"}},
		{pattern: `[a-]`, match: []string{"-"}, reject: []string{"b"}},
		{pattern: `[[:digit:][.-.]]`, match: []string{"7", "-"}, reject: []string{"x"}},
		{pattern: `[[=a=]]x`, match: []string{"ax"}, reject: []string{"bx"}},
		// Word anchors and GNU escapes.
		{pattern: `\<al`, match: []string{"alpha", "x alpha"}, reject: []string{"xalpha"}},
		{pattern: `ha\>`, match: []string{"alpha", "alpha x"}, reject: []string{"alphax"}},
		{pattern: `a\<`, reject: []string{"a", "a b", "ab"}},
		{pattern: `\<-`, reject: []string{"a -", "-"}},
		{pattern: `\bab\b`, match: []string{"x ab"}, reject: []string{"abc"}},
		{pattern: `\w\W`, match: []string{"a-"}, reject: []string{"ab"}},
		// Unknown escapes are literal characters in grep.
		{pattern: `\pL`, match: []string{"pL"}, reject: []string{"L"}},
		{pattern: `\d`, match: []string{"d"}, reject: []string{"1"}},
		// BRE operators.
		{pattern: `*a`, match: []string{"*a"}, reject: []string{"a"}},
		{pattern: `\(*a\)`, match: []string{"*a"}, reject: []string{"a"}},
		{pattern: `a\{,2\}b`, match: []string{"aab", "b"}},
		{pattern: `^a\|b$`, match: []string{"ax", "xb"}, reject: []string{"xa"}},
		{pattern: `a^b$c`, match: []string{"a^b$c"}},
		{pattern: `a\+`, match: []string{"a"}, reject: []string{"b"}},
		{pattern: `a+`, match: []string{"a+"}, reject: []string{"a"}},
		// ERE operators.
		{pattern: `a{,2}b`, extended: true, match: []string{"b", "aab"}},
		{pattern: `a{`, extended: true, match: []string{"a{"}, reject: []string{"a"}},
		{pattern: `a{1`, extended: true, match: []string{"a{1"}, reject: []string{"a"}},
		{pattern: `^(ab)**$`, extended: true, match: []string{"", "abab"}, reject: []string{"aba"}},
		{pattern: `x|`, extended: true, match: []string{"anything"}},
	} {
		dialect := posixDialect{extended: tc.extended}
		translated, err := translatePOSIX(tc.pattern, dialect)
		if err != nil {
			t.Errorf("translatePOSIX(%q, extended=%v): %v", tc.pattern, tc.extended, err)
			continue
		}
		matcher, err := compileLineRegexp(translated, asciiWordRune)
		if err != nil {
			t.Errorf("compile %q (from %q): %v", translated, tc.pattern, err)
			continue
		}
		for _, line := range tc.match {
			if !matcher.MatchString(line) {
				t.Errorf("%q (extended=%v) does not match %q", tc.pattern, tc.extended, line)
			}
		}
		for _, line := range tc.reject {
			if matcher.MatchString(line) {
				t.Errorf("%q (extended=%v) matches %q", tc.pattern, tc.extended, line)
			}
		}
	}
	for _, tc := range []struct {
		pattern  string
		extended bool
	}{
		{`[a`, false}, {`[[:foo:]]`, false}, {`[z-a]`, true}, {`a{2,1}`, true},
		{`\(a`, false}, {`a)`, true}, {`*a`, true}, {`a\`, false}, {`\(a\)\1`, false},
	} {
		if translated, err := translatePOSIX(tc.pattern, posixDialect{extended: tc.extended}); err == nil {
			t.Errorf("translatePOSIX(%q, extended=%v) = %q, want an error", tc.pattern, tc.extended, translated)
		}
	}
}

func TestLineRegexpCancellationWithinLine(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// Cancel from the first word assertion so the VM has already
	// started searching. Count visits instead of relying on a timeout.
	visits := 0
	matcher, err := compileLineRegexp(wordMarker(wordBoundaryAssertion, 0)+"target", func(r rune) bool {
		visits++
		if visits == 1 {
			cancel()
		}
		return asciiWordRune(r)
	})
	if err != nil {
		t.Fatal(err)
	}
	line := []byte(strings.Repeat("x", 65536) + " target")
	if matcher.matchContext(ctx, line) || visits == 0 || visits >= len(line) {
		t.Fatalf("canceled search visited %d word characters on a %d-byte line", visits, len(line))
	}
}

func TestLineRegexpWordAssertionSubmatches(t *testing.T) {
	translated, err := translatePOSIX(`\<\(a\|b\)\([a-z]*\)\>`, posixDialect{sed: true})
	if err != nil {
		t.Fatal(err)
	}
	matcher, err := compileLineRegexp(translated, asciiWordRune)
	if err != nil {
		t.Fatal(err)
	}
	matcher.Longest()
	if matcher.NumSubexp() != 2 {
		t.Fatalf("NumSubexp = %d, want 2", matcher.NumSubexp())
	}
	got := slices.Collect(matcher.submatchIndices(t.Context(), "xa alpha beta gab", true))
	want := [][]int{{3, 8, 3, 4, 4, 8}, {9, 13, 9, 10, 10, 13}}
	if len(got) != len(want) {
		t.Fatalf("matches = %v, want %v", got, want)
	}
	for i := range want {
		for j := range want[i] {
			if got[i][j] != want[i][j] {
				t.Fatalf("matches = %v, want %v", got, want)
			}
		}
	}
}

func writeTestTree(t *testing.T, workspace *vfs.FS, files map[string]string) {
	t.Helper()
	ctx := context.Background()
	for name, data := range files {
		if err := workspace.Mkdir(ctx, path.Dir(name), true); err != nil {
			t.Fatal(err)
		}
		if err := workspace.WriteFile(ctx, name, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
}

func runShellScript(t *testing.T, workspace *vfs.FS, script string) (string, string, int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	status, err := New().Run(context.Background(), workspace, script, &stdout, &stderr)
	if err != nil {
		t.Fatalf("Run(%q): %v", script, err)
	}
	return stdout.String(), stderr.String(), status
}

func TestSedLiteralAnchorCancellation(t *testing.T) {
	for _, tc := range []struct {
		pattern, input string
	}{
		{"^|xx", "axx"}, // cancel just after ^
		{"xx|^", "xxxx"},
		{"$|xx", "xxa"}, // cancel just before $
		{"xx|$", "xxxxa"},
	} {
		p, err := sedRegexp(tc.pattern, posixDialect{sed: true, extended: true, unicodeClasses: true})
		if err != nil {
			t.Fatal(err)
		}
		if string(p.literal) != "xx" || p.anchor == 0 {
			t.Fatalf("%q did not select the literal scanner", tc.pattern)
		}
		ctx, cancel := context.WithCancel(t.Context())
		count := 0
		for range p.matches(ctx, []byte(tc.input), false) {
			count++
			cancel()
		}
		cancel()
		if count != 1 {
			t.Errorf("%q yielded %d matches after cancellation at the first match", tc.pattern, count)
		}
	}
}

func TestSedGNUExtensions(t *testing.T) {
	ctx := context.Background()
	workspace, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := workspace.WriteFile(ctx, "/w", []byte("alpha beta\n")); err != nil {
		t.Fatal(err)
	}
	if err := workspace.WriteFile(ctx, "/u", []byte("beta\ngamma")); err != nil {
		t.Fatal(err)
	}
	if err := workspace.WriteFile(ctx, "/s", []byte("a\\nb\ttc\n")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ script, want string }{
		// Expected output from GNU sed 4.9.
		{`sed 's/a/\U&x/' w`, "AXlpha beta\n"},
		{`sed 's/\(al\)\(pha\)/\U\1\E\2/' w`, "ALpha beta\n"},
		{`sed 's/alpha/\U\l&/' w`, "aLPHA beta\n"},
		{`sed 's/alpha/\L\uALPHA/' w`, "Alpha beta\n"},
		{`sed 's/alpha beta/\u\L&X/' w`, "alpha betax\n"},
		{`sed 's/alpha/\Ux\Ey/' w`, "Xy beta\n"},
		{`sed -E 's/(al)(pha)/\1\U\2/' w`, "alPHA beta\n"},
		{`sed 's/a/\x41/;s/l/\o114/;s/p/\d080/;s/h/[\0]/' w`, "ALP[h]a beta\n"},
		{`sed 's/\<b/X/g;s/a\>/Y/g' w`, "alphY XetY\n"},
		{`sed 's/\</|/g' w`, "|alpha |beta\n"},
		{`sed 's/[/]/x/;s|[|]|y|' w`, "alpha beta\n"},
		{`sed 's/[\t]/T/;s/[\]/B/' s`, "aBnbTtc\n"},
		{`sed 's/\t/T/' s`, "a\\nbTtc\n"},
		// GNU sed adds the missing newline when an unterminated last
		// line is printed again.
		{`sed p u`, "beta\nbeta\ngamma\ngamma"},
		{`sed -n 'p;p' u`, "beta\nbeta\ngamma\ngamma"},
		{`sed 's/m/M/p' u`, "beta\ngaMma\ngaMma"},
	} {
		stdout, stderr, status := runShellScript(t, workspace, tc.script)
		if status != 0 || stdout != tc.want || stderr != "" {
			t.Errorf("%s: status %d, stdout %q, stderr %q; want %q", tc.script, status, stdout, stderr, tc.want)
		}
	}
}

func TestSearchBinaryFiles(t *testing.T) {
	workspace, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	writeTestTree(t, workspace, map[string]string{
		"/nul.bin": "alpha\x00beta\n", "/d/f1": "aa\nbb\ncc\ndd\x00\nee\n", "/d/p": "plain aa\n",
	})
	for _, tc := range []struct {
		script, stdout string
		stderr         bool
		status         int
	}{
		// GNU grep reports binary matches on standard error, with NUL as a
		// line terminator.
		{script: "grep alpha /nul.bin", stderr: true},
		{script: "grep -c 'a$' /nul.bin", stdout: "2\n"},
		{script: "grep -l alpha /nul.bin", stdout: "/nul.bin\n"},
		{script: "grep gamma /nul.bin", status: 1},
		{script: "grep -a alpha /nul.bin", stdout: "alpha\x00beta\n"},
		{script: "cat /nul.bin | grep beta", stderr: true},
		// ripgrep reports a binary match in place of the line. A stream's
		// first three bytes are searched before binary detection, so a
		// complete line inside them is printed; a named file is checked as a
		// whole, as ripgrep does with a memory map on Linux.
		{script: "rg alpha /nul.bin", stdout: "binary file matches (found \"\\0\" byte around offset 5)\n"},
		{script: "rg -c '^beta' /nul.bin", stdout: "1\n"},
		{script: "rg -n . /d/f1", stdout: "binary file matches (found \"\\0\" byte around offset 11)\n"},
		{script: "cat /d/f1 | rg -n .", stdout: "1:aa\nbinary file matches (found \"\\0\" byte around offset 11)\n"},
		{script: "cat /d/f1 | rg -c .", stdout: "5\n"},
		{script: "cat /nul.bin | rg -n alpha", stdout: "binary file matches (found \"\\0\" byte around offset 5)\n"},
		{script: "rg -n bb /d/f1", stdout: "binary file matches (found \"\\0\" byte around offset 11)\n"},
		{script: "cat /nul.bin | rg beta", stdout: "binary file matches (found \"\\0\" byte around offset 5)\n"},
		// During traversal, ripgrep stops searching a binary file.
		{script: "rg -c . /d", stdout: "/d/p:1\n"},
		{script: "rg -l bb /d", stdout: "", status: 1},
		{script: "rg -c aa /d", stdout: "/d/p:1\n"},
		{script: "rg -l aa /d | sort", stdout: "/d/f1\n/d/p\n"},
		{script: "rg aa /d | sort", stdout: "/d/f1: WARNING: stopped searching binary file after match (found \"\\0\" byte around offset 11)\n/d/f1:aa\n/d/p:plain aa\n"},
	} {
		stdout, stderr, status := runShellScript(t, workspace, tc.script)
		if status != tc.status || stdout != tc.stdout || (stderr != "") != tc.stderr {
			t.Errorf("%s: status %d, stdout %q, stderr %q; want status %d, stdout %q", tc.script, status, stdout, stderr, tc.status, tc.stdout)
		}
	}
}

func TestRipgrepIgnoreRules(t *testing.T) {
	workspace, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	writeTestTree(t, workspace, map[string]string{
		"/w/.ignore":         "*.log\n/top.txt\nbuild/\n!keep.log\n# comment\nsub/deep.txt\n",
		"/w/top.txt":         "needle\n",
		"/w/a/top.txt":       "needle\n",
		"/w/x.log":           "needle\n",
		"/w/keep.log":        "needle\n",
		"/w/build/out":       "needle\n",
		"/w/sub/deep.txt":    "needle\n",
		"/w/sub/other.txt":   "needle\n",
		"/w/sub/.rgignore":   "other.txt\n",
		"/w/sub/.ignore":     "!other.txt\n",
		"/w/sub/build":       "needle\n",
		"/w/a/sub/deep.txt":  "needle\n",
		"/w/a/.ignore":       "!x.log\n",
		"/w/a/x.log":         "needle\n",
		"/w/a/[x]":           "needle\n",
		"/w/a/.ignore-extra": "",
	})
	stdout, stderr, status := runShellScript(t, workspace, "cd /w && rg -l needle | sort")
	want := "a/[x]\na/sub/deep.txt\na/top.txt\na/x.log\nkeep.log\nsub/build\n"
	if status != 0 || stdout != want || stderr != "" {
		t.Errorf("status %d, stdout %q, stderr %q; want %q", status, stdout, stderr, want)
	}
	stdout, _, _ = runShellScript(t, workspace, "rg -l needle /w/sub /w/top.txt | sort")
	if want := "/w/sub/build\n/w/top.txt\n"; stdout != want {
		t.Errorf("explicit operands: stdout %q, want %q", stdout, want)
	}
	stdout, _, _ = runShellScript(t, workspace, "rg --no-ignore -c needle /w | wc -l")
	if strings.TrimSpace(stdout) != "11" {
		t.Errorf("--no-ignore listed %q files, want 11", strings.TrimSpace(stdout))
	}
}
