//go:build darwin || linux

package conformance

import (
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// Case-specific fixtures. Names sort before "." in the C locale, and file
// contents exercise binary data and backslashes inside bracket expressions.
var (
	adversarialRouteFiles = []extraFile{{name: "+page.svelte", data: "p\n"}, {name: "+layout.svelte", data: "l\n"}, {name: ",comma", data: "c\n"}}
	adversarialBinary     = extraFile{name: "nul.bin", data: "alpha\x00beta\n"}
	adversarialBackslash  = extraFile{name: "slash.txt", data: "a\\b\nd\n1\nw\n.\n"}
	adversarialIgnore     = extraFile{name: ".ignore", data: "a.txt\n"}
)

// Listings that GNU and BSD produce identically.
func TestAdversarialListing(t *testing.T) {
	t.Run("ls_all_sorts_dot_entries_bytewise", func(t *testing.T) {
		// In the C locale "+" and "," sort before ".", so the dot entries
		// are not always first. SvelteKit route files use this prefix.
		compareFiles(t, `ls -a`, adversarialRouteFiles...)
	})
	t.Run("ls_all_directory_operand", func(t *testing.T) {
		compareFiles(t, `ls -a .`, adversarialRouteFiles...)
	})
	t.Run("ls_long_empty_directory_total", func(t *testing.T) {
		// Both dialects print the block total, which is 0 for an empty
		// directory listed without -a.
		compareStatus(t, `ls -l emptydir`)
	})
	t.Run("ls_long_symlink_type", func(t *testing.T) {
		// ls -l marks a link with "l". AgentFS prints Go's "L".
		runOracle(t, oracleCase{script: `ls -l dir/link | sed 's/^\(.\).*/\1/'`, links: true, exactStatus: true})
	})
	t.Run("ls_long_dangling_symlink_type", func(t *testing.T) {
		runOracle(t, oracleCase{script: `ls -ld dir/dangling | sed 's/^\(.\).*/\1/'`, links: true, exactStatus: true})
	})
	for _, args := range []string{"dir", "-a dir"} {
		t.Run("tree_symlink_targets/"+args, func(t *testing.T) {
			// tree shows each link's target after an arrow.
			runOracle(t, oracleCase{script: "tree " + args, reference: "tree --noreport --charset UTF-8 -n -N " + args, links: true})
		})
	}
}

func TestAdversarialHeadTailOperands(t *testing.T) {
	// Both dialects print a header for an operand that cannot be read and
	// continue with the next operand.
	for _, script := range []string{
		`head -n 1 a.txt dir; echo $?`,
		`head -n 1 dir a.txt; echo $?`,
	} {
		t.Run(script, func(t *testing.T) { compareStatus(t, script) })
	}
}

// sort exits with status 2 on an unreadable input in both dialects.
func TestAdversarialSortStatus(t *testing.T) {
	for _, script := range []string{
		`sort missing; echo $?`,
		`sort a.txt missing; echo $?`,
		`sort -n missing a.txt; echo $?`,
		`sort dir; echo $?`,
		`sort -u dir; echo $?`,
	} {
		t.Run(script, func(t *testing.T) { compareStatus(t, script) })
	}
}

// POSIX regular expressions that GNU and BSD grep agree on. AgentFS passes
// them to Go's regexp package, which assigns different meanings to the same
// spelling without reporting an error.
func TestAdversarialRegexDialect(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		files        []extraFile
	}{
		// \< and \> are word anchors. Go reads them as literal < and >.
		{"bre_word_start", `grep '\<alp' a.txt; echo $?`, nil},
		{"bre_word_end", `grep 'alpha\>' a.txt; echo $?`, nil},
		{"ere_word_anchors", `grep -E '\<alpha\>' a.txt; echo $?`, nil},
		{"ere_word_end", `grep -E 'a\>' a.txt b.txt; echo $?`, nil},
		{"count_word_start", `grep -c '\<b' a.txt`, nil},
		// A backslash is literal inside a bracket expression.
		{"bracket_backslash_dot", `grep -c '[\.]' slash.txt`, []extraFile{adversarialBackslash}},
		{"bracket_backslash_d", `grep '[\d]' slash.txt`, []extraFile{adversarialBackslash}},
		{"bracket_backslash_w", `grep '[\w]' slash.txt`, []extraFile{adversarialBackslash}},
		{"ere_bracket_backslash_d", `grep -E '[\d]' slash.txt`, []extraFile{adversarialBackslash}},
		{"bracket_only_backslash", `grep -c '[\]' slash.txt; echo $?`, []extraFile{adversarialBackslash}},
		// \p is not a Unicode class escape in POSIX grep.
		{"ere_p_escape", `grep -E '\pL' a.txt; echo $?`, nil},
		// The s delimiter does not terminate the regex inside brackets.
		{"sed_delimiter_in_bracket", `sed 's/[/]/x/' a.txt; echo $?`, nil},
		{"sed_delimiter_in_bracket_match", `echo 'a/b' | sed 's/[/]/|/'`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) { compareFiles(t, tc.script, tc.files...) })
	}
}

// ripgrepMajor reports the reference ripgrep's major version, or 0.
func ripgrepMajor(t *testing.T) int {
	t.Helper()
	path, err := exec.LookPath("rg")
	if err != nil {
		return 0
	}
	out, err := exec.Command(path, "--version").Output()
	if err != nil {
		return 0
	}
	match := regexp.MustCompile(`^ripgrep (\d+)\.`).FindSubmatch(out)
	if match == nil {
		return 0
	}
	major, _ := strconv.Atoi(string(match[1]))
	return major
}

// rg uses the same ripgrep binary on both platforms. AgentFS approximates it
// with Go's regexp package and its own traversal.
func TestAdversarialRipgrep(t *testing.T) {
	t.Run("word_boundary_escapes", func(t *testing.T) {
		// ripgrep 14 and later read \< and \> as word boundaries; older
		// releases reject them with status 2. Compare only against 14+.
		if ripgrepMajor(t) < 14 {
			t.Skip("reference ripgrep predates \\< and \\> word boundaries")
		}
		compareStatus(t, `rg '\<alpha' a.txt; echo $?`)
		compareStatus(t, `rg 'alpha\>' a.txt; echo $?`)
	})
	for _, tc := range []struct {
		name, script string
		files        []extraFile
	}{
		// Rust regex rejects the {,n} quantifier with status 2.
		{"open_lower_bound_is_error", `rg 'a{,2}' b.txt; echo $?`, nil},
		// An explicitly named binary file reports a match without printing
		// the raw NUL byte.
		{"binary_file_operand", `rg alpha nul.bin; echo $?`, []extraFile{adversarialBinary}},
		// Recursive search skips binary files.
		{"recursive_skips_binary", `rg -l alpha | sort`, []extraFile{adversarialBinary}},
		{"recursive_count_skips_binary", `rg -c beta | sort`, []extraFile{adversarialBinary}},
		// .ignore files apply without a Git repository.
		{"dot_ignore_file", `rg -l alpha | sort`, []extraFile{adversarialIgnore}},
		{"dot_ignore_file_explicit_root", `rg -n alpha . | sort`, []extraFile{adversarialIgnore}},
	} {
		t.Run(tc.name, func(t *testing.T) { compareFiles(t, tc.script, tc.files...) })
	}
}

// GNU-only behavior. BSD tools differ here, so these cases run against GNU
// (Linux CI) only, following the policy of preferring GNU semantics.
func TestAdversarialGNUText(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("GNU sed and grep semantics; BSD differs")
	}
	for _, tc := range []struct {
		name, script string
		files        []extraFile
	}{
		// GNU sed ends every printed copy of an unterminated last line with
		// a newline except the final output. BSD and AgentFS concatenate.
		{"sed_print_unterminated_last_line", `sed p b.txt`, nil},
		{"sed_double_print_unterminated", `sed -n 'p;p' b.txt`, nil},
		{"sed_substitute_print_unterminated", `sed 's/m/M/p' b.txt`, nil},
		// GNU sed case-conversion escapes in the replacement.
		{"sed_upper_case_escape", `sed 's/a/\U&/' a.txt`, nil},
		{"sed_upper_rest_escape", `sed -E 's/(al)(pha)/\1\U\2/' a.txt`, nil},
		{"sed_case_first_escapes", `sed 's/alpha/\u&/' a.txt; echo ALPHA | sed 's/ALPHA/\l&/'`, nil},
		// GNU sed word anchors.
		{"sed_word_start", `sed 's/\<a/X/g' a.txt`, nil},
		{"sed_word_end", `sed 's/a\>/X/g' a.txt`, nil},
		{"sed_address_word_start", `sed -n '/\<b/p' a.txt`, nil},
		// GNU grep {,n} means zero to n.
		{"grep_open_lower_bound", `grep -E 'a{,2}' b.txt; echo $?`, nil},
		// GNU grep reports a binary match on stderr and prints no line.
		{"grep_binary_file", `grep alpha nul.bin; echo $?`, []extraFile{adversarialBinary}},
		{"grep_recursive_binary_file", `grep -r beta . | sort`, []extraFile{adversarialBinary}},
	} {
		t.Run(tc.name, func(t *testing.T) { compareFiles(t, tc.script, tc.files...) })
	}
}

// Regression guards that currently pass on both platforms.
func TestAdversarialTextGuards(t *testing.T) {
	for _, script := range []string{
		`grep -rc alpha . | sort`, `grep -rw alph . | sort`, `grep -x '' a.txt; echo $?`, `grep -w '' a.txt; echo $?`,
		`grep 'alpha\|gamma' a.txt b.txt`, `grep -r alpha missing dir; echo $?`, `grep -cv alpha a.txt b.txt`,
		`grep -E '[' a.txt; echo $?`, `grep alpha a.txt -n`, `echo 'ba ab' | grep -w 'a.*'`, `grep -F -w '' a.txt; echo $?`,
		`rg -c '' empty; echo $?`, `rg -x '' a.txt; echo $?`, `rg alpha a.txt missing; echo $?`, `rg -w al a.txt; echo $?`,
		`sed -n '/alpha/,1p' a.txt`, `sed -n '3,/alpha/p' a.txt b.txt`, `sed '/beta/,/beta/d' a.txt b.txt`, `sed 's/a/b/g' a.txt > a.txt; cat a.txt`,
		`sed -E 's/(x)?a/[\1]/' a.txt`, `sed 's/x*$/!/' a.txt`, `sed 's/a*/<&>/g' b.txt`,
		`tail -n 1 b.txt a.txt`, `tail -n -0 a.txt`, `cat a.txt dir; echo $?`,
		`uniq dir; echo $?`, `wc -l missing; echo $?`, `sort -ru < a.txt`,
		`echo '1 b
1 a
2
10
-1' | sort -n`,
	} {
		t.Run(script, func(t *testing.T) { compareStatus(t, script) })
	}
}

// GNU and BSD reject a line count beyond the integer range, and AgentFS
// follows them. uutils coreutils (the default on Ubuntu 25.10 and later,
// including CI's ubuntu-latest) treats it as unlimited, so each case is
// skipped where the reference accepts the count.
func TestAdversarialOversizedLineCount(t *testing.T) {
	const huge = "99999999999999999999"
	for _, args := range [][]string{{"head", "-n", huge}, {"tail", "-n", huge}, {"tail", "-n", "+" + huge}} {
		script := strings.Join(args, " ") + " a.txt"
		t.Run(script, func(t *testing.T) {
			if referenceAccepts(t, args[0], append(args[1:], os.DevNull)...) {
				t.Skipf("reference %s accepts an out-of-range count (uutils coreutils); GNU and BSD reject it", args[0])
			}
			compareStatus(t, script)
		})
	}
}
