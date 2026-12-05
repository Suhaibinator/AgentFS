//go:build darwin || linux

package conformance

import (
	"math/rand"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
)

func TestUnixText(t *testing.T) {
	scripts := []string{
		"echo", "echo -- alpha", "echo 'two words' '' beta",
		"true", "false", "true --", "false unused", "false || echo recovered", "true && echo ready",
		"cat", "cat a.txt b.txt", "cat b.txt a.txt", "cat -n b.txt", "cat -n a.txt",
		"cat -nn a.txt", "cat -- a.txt", "cat missing", "cat missing a.txt", "cat a.txt missing b.txt",
		"cat dir a.txt", "cat < b.txt", "cat - a.txt - < b.txt", "cat 'two words'",
		"tail -n 0 a.txt", "tail -n +2 a.txt", "tail -n +0 b.txt",
		"head -n", "head -n bad a.txt", "tail -n", "tail -n bad a.txt",
		"head -n +1 a.txt", "head -n1 a.txt b.txt", "tail -n1 a.txt b.txt", "head -1 a.txt empty b.txt",
		"head -1 missing a.txt", "tail -n 1 missing b.txt", "head -1 a.txt missing b.txt",
		"tail -n 1 a.txt missing b.txt",
		"head --lines=2 a.txt", "tail --lines=2 a.txt", "head -- a.txt", "tail -- b.txt",
		"sort a.txt b.txt", "sort -r a.txt b.txt", "sort -u a.txt b.txt", "sort missing a.txt",
		"sort -n < b.txt", "sort - - a.txt < b.txt",
		"echo '2 x\n-10\n0.01\n-0.5\n.5\n  2 y\n+3\n2.00\n.01\n  -0' | sort -n",
		"echo '2 x\n-10\n0.01\n-0.5\n.5\n  2 y\n+3\n2.00\n.01\n  -0' | sort -nur",
		"echo '184467440737095516162\n184467440737095516161\n-999999999999999999990' | sort -n",
		"uniq -d b.txt", "uniq -du a.txt",
		"uniq --invalid-option a.txt", "sort a.txt b.txt | " + normalizedUniqCount, "uniq < empty",
		"echo '  x\nx\n  x\n\n' | sort | uniq",
		"cat a.txt b.txt | grep -n beta | uniq", "grep -n alpha a.txt | head -1",
		"cat b.txt | sort | tail -1", "grep -v alpha a.txt > out; wc -l < out | sed -E 's/^[ ]+//'",
	}
	for _, script := range scripts {
		compare(t, script)
	}
}

func TestUnixCatNumberingAcrossOperands(t *testing.T) {
	// BSD restarts numbering for each operand. A single stream gives the
	// continuous numbering that AgentFS uses, including a split line.
	compareWith(t, "cat -n b.txt a.txt", "cat b.txt a.txt | cat -n", nil)
	compareWith(t, "cat -n a.txt a.txt", "cat a.txt a.txt | cat -n", nil)
}

// wc pads numeric fields on BSD. Remove only the padding before the known
// count columns, leaving any spaces inside the filename intact.
func normalizeWCCounts(columns int) func(string) string {
	return func(output string) string {
		lines := strings.Split(output, "\n")
		for i, line := range lines {
			if line == "" {
				continue
			}
			var counts []string
			for range columns {
				line = strings.TrimLeft(line, " ")
				end := strings.IndexByte(line, ' ')
				if end < 0 {
					counts = append(counts, line)
					line = ""
					break
				}
				counts = append(counts, line[:end])
				line = line[end+1:]
			}
			if line != "" {
				counts = append(counts, line)
			}
			lines[i] = strings.Join(counts, " ")
		}
		return strings.Join(lines, "\n")
	}
}

func TestUnixWC(t *testing.T) {
	for _, probe := range []struct {
		script  string
		columns int
	}{
		{"wc < b.txt", 3},
		{"wc -lwm a.txt b.txt empty", 3},
		{"wc -l a.txt missing b.txt", 1},
		{"wc -l 'two words'", 1},
		{"wc -z a.txt", 1},
		{"wc -lmm a.txt", 2},
		{"wc -c a.txt a.txt", 1},
		{"wc -w < empty", 1},
	} {
		compareWith(t, probe.script, probe.script, normalizeWCCounts(probe.columns))
	}
}

func TestUnixTextSearch(t *testing.T) {
	scripts := []string{
		"grep", "grep -e", "grep --invalid-option", "grep '[' a.txt",
		"grep 'gamma$' b.txt", "grep -nH 'gamma$' b.txt", "grep -Hh alpha a.txt",
		"grep -w alpha a.txt", "grep -x '^alpha$' a.txt", "grep -wx alpha a.txt",
		"grep -e '' a.txt", "grep -e '' empty", "grep -v '' a.txt", "grep -- -x a.txt",
		"grep 'alpha\nbeta' a.txt", "grep 'alpha\n' a.txt", "grep -e alpha -egamma a.txt b.txt",
		"grep -c absent a.txt b.txt", "grep -l beta a.txt b.txt",
		"grep -q alpha missing a.txt",
		"grep alpha missing a.txt", "grep alpha dir a.txt",
		"grep -n beta - b.txt < a.txt", "grep -l beta - b.txt < a.txt", "grep beta < b.txt",
		"grep -r alpha dir", "grep -r alpha dir dir/a.txt", "grep -rh alpha dir",
		"grep -E 'alpha|gamma' a.txt b.txt", "grep 'alph[a]' a.txt",
		"grep 'alpha\\{1,2\\}' a.txt", "grep 'alpha\\+' a.txt", "grep 'alpha+' a.txt",
		"grep -E 'a{0}' a.txt", "grep -E 'a\\+' a.txt", "grep -i '[A-Z]' a.txt",
		"echo 'a.a\naxa\n a.a \n' | grep -Fwx 'a.a'", "echo '-alpha-' | grep -Fw -- '-alpha-'",
		"echo 'alpha alpha' | grep -w 'alpha alpha'",
		"grep 'a\\(lph\\)a' a.txt",
		"echo 'a^b\na$b\na.b' | grep 'a^b'",
		"echo 'a^b\na$b\na.b' | grep 'a$b'",
		"echo 'a+\na?\nb+c' | grep '\\+'",
		"echo 'x\n(\n)\n]\n1\n-' | grep '[][:alpha:]()]'",
		"rg", "rg -e", "rg -ZzZz", "rg '[' a.txt", "rg -F '\\n' a.txt", "rg 'alpha\nbeta' a.txt",
		"rg -nH 'gamma$' b.txt", "rg -I alpha a.txt empty", "rg --no-filename alpha a.txt empty",
		"rg -e alpha -egamma a.txt b.txt", "rg -c absent a.txt b.txt",
		"rg -l beta a.txt b.txt", "rg -cl beta a.txt b.txt", "rg -lc beta a.txt b.txt",
		"rg alpha missing a.txt", "rg -q alpha missing a.txt",
		"rg -n beta - b.txt < a.txt", "rg -l beta - b.txt < a.txt", "rg beta < b.txt",
		"rg -n gamma b.txt b.txt", "rg -n alpha dir", "rg -n alpha ./dir",
		"rg -n alpha a.txt dir", "rg -n alpha dir a.txt",
		"rg -n hidden", "rg --hidden -n hidden", "rg -n hidden .hidden",
		"cat a.txt | rg -n beta", "echo 'éα\nxα\nα\n α ' | rg -w α",
		"echo 'a.b\na.b.\na b' | rg -xF a.b",
	}

	// rg may print different files in a different order when it uses several workers.
	unordered := map[string]bool{
		"rg -e alpha -egamma a.txt b.txt": true,
		"rg -l beta a.txt b.txt":          true,
		"rg -cl beta a.txt b.txt":         true,
		"rg -lc beta a.txt b.txt":         true,
		"rg -n beta - b.txt < a.txt":      true,
		"rg -l beta - b.txt < a.txt":      true,
		"rg -n alpha a.txt dir":           true,
		"rg -n alpha dir a.txt":           true,
	}
	for i, script := range scripts {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			// ripgrep 14 made the later of -c and -l win; ripgrep 13 (still
			// packaged by some Linux distributions) lets -c override -l in
			// either order. AgentFS follows the current release.
			if script == "rg -cl beta a.txt b.txt" && referenceRGMajor(t) < 14 {
				t.Skip("reference ripgrep predates last-wins -c/-l parsing")
			}
			if unordered[script] {
				compareWith(t, script, script, groupRGByFile)
				return
			}
			compare(t, script)
		})
	}
}

// GNU and BSD uniq use different widths for -c. Normalize the count before
// any generated downstream command consumes that text.
const normalizedUniqCount = "uniq -c | sed -E 's/^ *([0-9]+) /\\1 /'"

func TestUnixTextPipelineSweep(t *testing.T) {
	random := rand.New(rand.NewSource(24683))
	sources := []string{"cat a.txt", "cat b.txt | sort", "cat a.txt b.txt | sort", "cat b.txt a.txt", "cat empty", "echo 'x\n\nx\n0\n0.00\n-2\n+2'", "echo 'beta\nbeta'", "echo 'alpha\nbeta\nAlpha\ngamma\nalpha'"}
	filters := []string{"head -1", "tail -2", "sort", "sort -r", "sort -n", "sort -nu", "uniq", normalizedUniqCount, "uniq -d", "uniq -u", "grep -in alpha", "grep -Fv beta", "grep -c '^$'", "rg -n 'alpha|beta'", "rg -Fv beta", "sed 's/a/A/g'", "sed -n '1p;$p'"}
	for i := range 96 {
		script := sources[random.Intn(len(sources))]
		for stages := 1 + random.Intn(3); stages > 0; stages-- {
			script += " | " + filters[random.Intn(len(filters))]
		}
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			compare(t, script)
		})
	}
}

// referenceRGMajor reports the major version of the reference ripgrep, or 0
// when it is unavailable or its version line cannot be read.
func referenceRGMajor(t *testing.T) int {
	t.Helper()
	out, err := exec.Command(filepath.Join(unixTools, "rg"), "--version").Output()
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(out))
	if len(fields) < 2 || fields[0] != "ripgrep" {
		return 0
	}
	major, err := strconv.Atoi(strings.SplitN(fields[1], ".", 2)[0])
	if err != nil {
		return 0
	}
	return major
}

// Group parallel rg results by path, keeping each file's line sequence.
func groupRGByFile(output string) string {
	lines := strings.Split(strings.TrimSuffix(output, "\n"), "\n")
	key := func(line string) string {
		file, _, _ := strings.Cut(line, ":")
		return file
	}
	sort.SliceStable(lines, func(i, j int) bool { return key(lines[i]) < key(lines[j]) })
	ending := ""
	if strings.HasSuffix(output, "\n") {
		ending = "\n"
	}
	return strings.Join(lines, "\n") + ending
}

func TestUnixEchoNoNewline(t *testing.T) {
	for i, script := range []string{"echo -n", "echo -n -n alpha", "echo -n 'two words' | cat"} {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			reference := script
			if runtime.GOOS == "darwin" {
				reference = "/bin/" + script
			}
			compareWith(t, script, reference, nil)
		})
	}
}

func TestUnixTextSearchSweep(t *testing.T) {
	random := rand.New(rand.NewSource(92062))
	probes := []struct {
		tool     string
		patterns []string
	}{
		{"grep", []string{"alpha", "beta$", "[[:alnum:]()]+", "[][:alpha:]()]", "[^][:alpha:]()]", "[a-z]\\{2\\}", "a\\(lph\\)a", "a\\+", "^$", "[[]", ""}},
		{"grep -E", []string{"alpha|beta", "b(et)+a", "a{0,2}", "[[:alnum:]()]+", "[][:alpha:]()]", "[^][:alpha:]()]", "^$", "[[]", ""}},
		{"rg", []string{"alpha|beta", "b(et)+a", "a{0,2}", "[[:alnum:]()]+", "[^][:alpha:]()]", "a$", "^$", "\\[", ""}},
	}
	flags := []string{"", "-n", "-i", "-v", "-F", "-c", "-l", "-q", "-w", "-x", "-H", "-vx", "-inx"}
	operands := []string{"a.txt", "b.txt", "empty", "a.txt b.txt", "a.txt a.txt", "- b.txt < a.txt", "< b.txt"}
	for i := range 108 {
		probe := probes[random.Intn(len(probes))]
		flag := flags[random.Intn(len(flags))]
		if probe.tool == "grep -E" && flag == "-F" {
			flag = "-n"
		}
		operand := operands[random.Intn(len(operands))]
		pattern := probe.patterns[random.Intn(len(probe.patterns))]
		script := probe.tool + " " + flag + " -e '" + pattern + "' " + operand
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			if probe.tool == "rg" && (operand == "a.txt b.txt" || operand == "- b.txt < a.txt") {
				compareWith(t, script, script, groupRGByFile)
				return
			}
			compare(t, script)
		})
	}
}

func TestUnixRipgrepUnicodeShorthand(t *testing.T) {
	const input = "echo 'é\nⅧ\n١\n\u00a0\n!\n\\w'"
	for _, pattern := range []string{`\w`, `\W`, `\d`, `\D`, `\s`, `\S`, `[\w!]`, `[^\D]`, `[\W\d]`, `[\S]`, `\\w`, `[[:digit:]١]`, `[\[\]\&\~\-]`} {
		t.Run(pattern, func(t *testing.T) {
			compare(t, input+" | rg -x -e '"+pattern+"'")
		})
	}
	requireUnchangedFailure(t, `rg -e 'a\b' a.txt`)
	requireUnchangedFailure(t, `rg -e 'a\B' a.txt`)
	requireUnchangedFailure(t, `rg -e '[a-z&&[^b]]' a.txt`)
	requireUnchangedFailure(t, `grep -R alpha .`)
	compare(t, `grep -e '\141' a.txt; echo $?`)
	compare(t, `grep -E -e '\141' a.txt; echo $?`)
}

func TestUnixGrepConflictingMatchers(t *testing.T) {
	for _, options := range []string{"-E -F", "-F -E", "-EF", "-FE"} {
		t.Run(options, func(t *testing.T) {
			script := "grep " + options + " 'alpha.' a.txt"
			requireShellRejection(t, script, 2, "conflicting matcher options", "grep -F for fixed strings or grep -E")
			if runtime.GOOS == "linux" {
				compare(t, script+"; echo $?")
			}
		})
	}
}

func TestUnixTextSearchStatuses(t *testing.T) {
	probes := []string{
		"grep alpha a.txt", "grep absent a.txt", "grep '[' a.txt", "grep absent missing",
		"grep -q alpha missing a.txt", "grep -qc absent a.txt", "grep -qc alpha a.txt", "rg alpha a.txt", "rg absent a.txt", "rg '[' a.txt",
		"rg absent missing", "rg -q alpha missing a.txt",
	}
	for i, probe := range probes {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			compare(t, probe+"; echo $?")
		})
	}
}

func TestUnixSearchBinaryAsText(t *testing.T) {
	for _, script := range []string{
		"grep -an alpha .binary", "grep --text alpha < .binary",
		"rg -an alpha .binary", "rg --text alpha < .binary",
	} {
		t.Run(script, func(t *testing.T) {
			compareFixtures(t, script, script, nil, false, fixtureFile{".binary", "alpha\nalpha\x00beta\n", 0644})
		})
	}
}

func TestUnixNumericSortSweep(t *testing.T) {
	random := rand.New(rand.NewSource(71503))
	values := []string{"-99999999999999999999999999", "-12345678.456", "-0.009", "-0", "-.9", " +32", "0", ".03", "01.0", "1a", "  \t1b", "8.007", "2.5 text", "1.000", "junk", "18446744073709551615.1", "18446744073709551615.2", ""}
	flags := []string{"-n", "-nr", "-nu", "-nru"}
	for i := range 48 {
		var lines []string
		for range 9 {
			lines = append(lines, values[random.Intn(len(values))])
		}
		script := "echo '" + strings.Join(lines, "\n") + "' | sort " + flags[random.Intn(len(flags))]
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			compare(t, script)
		})
	}
}
