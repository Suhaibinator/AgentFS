package shell

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/Suhaibinator/AgentFS/scm"
	"mvdan.cc/sh/v3/pattern"
)

const gitTagListUsage = "Use git tag -l 'PATTERN' to list tags"

// Options that create, delete or verify tags. Tags are read from the provider
// and this workspace cannot publish them.
var gitTagWriteOptions = map[string]bool{
	"-a": true, "--annotate": true, "-s": true, "--sign": true, "--no-sign": true,
	"-u": true, "--local-user": true, "-m": true, "--message": true, "-F": true, "--file": true,
	"-e": true, "--edit": true, "--no-edit": true, "-f": true, "--force": true,
	"-d": true, "--delete": true, "-v": true, "--verify": true, "--trailer": true,
	"--cleanup": true, "--create-reflog": true,
}

type gitUnsupportedError string

func (e gitUnsupportedError) Error() string { return string(e) }
func (e gitUnsupportedError) Unwrap() error { return scm.ErrUnsupported }

// tag lists tags as git tag -l does: names matching any pattern, in
// refname or version order. Tags are read-only in the workspace.
func (r gitRepo) tag(ctx context.Context, args []string) error {
	list, literal := false, false
	sortKey := "refname"
	var patterns []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case literal || arg == "-" || !strings.HasPrefix(arg, "-"):
			patterns = append(patterns, arg)
			continue
		case arg == "--":
			literal = true
			continue
		case arg == "-l" || arg == "--list":
			list = true
			continue
		case arg == "--sort":
			if i+1 == len(args) {
				return fmt.Errorf("option --sort requires a value. Use git tag --sort=v:refname")
			}
			i++
			sortKey = args[i]
			continue
		case strings.HasPrefix(arg, "--sort="):
			sortKey = strings.TrimPrefix(arg, "--sort=")
			continue
		case arg == "--no-sort":
			sortKey = "refname"
			continue
		}
		name, _, _ := strings.Cut(arg, "=")
		if !strings.HasPrefix(arg, "--") {
			name = arg[:2]
		}
		if gitTagWriteOptions[name] {
			return fmt.Errorf("tags are read-only in this workspace: unsupported git tag option %q. %s", name, gitTagListUsage)
		}
		return fmt.Errorf("unsupported git tag option %q. Use git tag -l 'PATTERN' or git tag --sort=-v:refname", arg)
	}
	if !list && len(patterns) > 0 {
		return fmt.Errorf("tags are read-only in this workspace: cannot create tag %q. %s", patterns[0], gitTagListUsage)
	}
	reverse := strings.HasPrefix(sortKey, "-")
	var compare func(a, b string) int
	switch strings.TrimPrefix(sortKey, "-") {
	case "refname":
		compare = strings.Compare
	case "version:refname", "v:refname":
		compare = gitVersionCompare
	default:
		return fmt.Errorf("unsupported git tag sort key %q. Use --sort=refname or --sort=v:refname, with a leading - to reverse", sortKey)
	}
	var matchers []*regexp.Regexp
	for _, p := range patterns {
		// As in git, a malformed pattern matches nothing.
		expr, err := pattern.Regexp(gitPatternBytes(p), pattern.EntireString|pattern.NoGlobStar)
		if err != nil {
			continue
		}
		if re, err := regexp.Compile(expr); err == nil {
			matchers = append(matchers, re)
		}
	}
	tags, err := scm.ListTags(ctx, r.provider, r.mount.Repository)
	if errors.Is(err, scm.ErrUnsupported) {
		return gitUnsupportedError(fmt.Sprintf("provider %q cannot list tags", r.mount.Provider))
	}
	if err != nil {
		return err
	}
	seen := make(map[string]bool, len(tags))
	names := make([]string, 0, len(tags))
	for _, tag := range tags {
		// A name the workspace cannot show or check out is left out, as the
		// providers do, so that one such tag does not hide the others.
		if !scm.ValidTagName(tag.Name) {
			continue
		}
		if seen[tag.Name] {
			return fmt.Errorf("provider %q returned a duplicate tag name %q", r.mount.Provider, tag.Name)
		}
		seen[tag.Name] = true
		matched := len(patterns) == 0
		for _, re := range matchers {
			if re.MatchString(gitPatternBytes(tag.Name)) {
				matched = true
				break
			}
		}
		if matched {
			names = append(names, tag.Name)
		}
	}
	slices.SortStableFunc(names, func(a, b string) int {
		if reverse {
			return compare(b, a)
		}
		return compare(a, b)
	})
	var out strings.Builder
	for _, name := range names {
		out.WriteString(name)
		out.WriteByte('\n')
	}
	return writeText(r.call.Stdout, out.String())
}

// gitVersionCompare orders names as git's version:refname sort does when
// versionsort.suffix is not set. It returns a negative, zero or positive
// result.
//
// Names compare byte by byte up to their first difference. When that
// difference is not inside a run of digits, the byte values decide (a name
// that ends first is smaller). When it is, the whole digit runs that hold it
// are compared as numbers instead; see compareDigitRuns.
func gitVersionCompare(l, r string) int {
	i := 0
	for i < len(l) && i < len(r) && l[i] == r[i] {
		i++
	}
	if i == len(l) && i == len(r) {
		return 0
	}
	// start is where the digit run that the shared prefix ends with begins,
	// or i if the prefix does not end with a digit.
	start := i
	for start > 0 && isASCIIDigit(l[start-1]) {
		start--
	}
	lDigit, rDigit := i < len(l) && isASCIIDigit(l[i]), i < len(r) && isASCIIDigit(r[i])
	// The difference lies in digit runs when both names have a digit there,
	// or when one name's run continues past the shared digits and the
	// other's stops.
	if (lDigit && rDigit) || ((lDigit || rDigit) && start < i) {
		if c := compareDigitRuns(digitRun(l, start), digitRun(r, start)); c != 0 {
			return c
		}
	}
	return byteAt(l, i) - byteAt(r, i)
}

// compareDigitRuns compares two digit runs that start at the same place and
// differ, or returns 0 when the byte at the first difference decides. A run
// with no leading zero is an integer. Integers compare by value: the longer is
// bigger, and between two of one length the first differing digit decides. A
// run with a leading zero is a fraction ("012" is like .012), and every fraction
// sorts before every integer. Of two fractions, the one with more leading
// zeros is smaller; with as many leading zeros, the first differing byte
// decides, as in plain text, even when it is the byte after one of the runs.
// The last digit of a run is never counted as a leading zero, so "0" is the
// integer zero and "00" is a fraction with one leading zero. This gives the
// documented example order 000 < 00 < 01 < 010 < 09 < 0 < 1 < 9 < 10.
func compareDigitRuns(a, b string) int {
	za, zb := leadingZeros(a), leadingZeros(b)
	switch {
	case za != zb:
		return zb - za
	case za == 0 && len(a) != len(b):
		return len(a) - len(b)
	}
	return 0
}

// leadingZeros counts the zeros that start the digit run s, not counting its
// last digit.
func leadingZeros(s string) int {
	n := 0
	for n < len(s)-1 && s[n] == '0' {
		n++
	}
	return n
}

// digitRun returns the run of digits in s that starts at start.
func digitRun(s string, start int) string {
	end := start
	for end < len(s) && isASCIIDigit(s[end]) {
		end++
	}
	return s[start:end]
}

// byteAt returns s[i], or -1 past the end of s, so that a name sorts before
// any longer name that it is a prefix of.
func byteAt(s string, i int) int {
	if i < len(s) {
		return int(s[i])
	}
	return -1
}

func isASCIIDigit(c byte) bool { return '0' <= c && c <= '9' }
