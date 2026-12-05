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

// gitVersionCompare orders names as git's version:refname sort does,
// following the documented rules of strverscmp: digit runs compare as
// integers, and a run with leading zeros sorts as a fraction before one
// without. It returns a negative, zero or positive result.
//
// It is adapted from musl libc's MIT-licensed strverscmp
// (src/string/strverscmp.c); see THIRD_PARTY_NOTICES. It is not derived
// from git's GPL versioncmp.c.
func gitVersionCompare(l, r string) int {
	at := func(s string, i int) byte {
		if i < len(s) {
			return s[i]
		}
		return 0
	}
	digit := func(c byte) bool { return c >= '0' && c <= '9' }
	// dp is the start of the digit run containing the first difference, and
	// zeros reports whether that run so far consists only of zeros.
	i, dp, zeros := 0, 0, true
	for ; at(l, i) == at(r, i); i++ {
		c := at(l, i)
		if c == 0 {
			return 0
		}
		if !digit(c) {
			dp, zeros = i+1, true
		} else if c != '0' {
			zeros = false
		}
	}
	if at(l, dp)-'1' < 9 && at(r, dp)-'1' < 9 {
		// Integer runs without leading zeros: the longer run is larger.
		j := i
		for ; digit(at(l, j)); j++ {
			if !digit(at(r, j)) {
				return 1
			}
		}
		if digit(at(r, j)) {
			return -1
		}
	} else if zeros && dp < i && (digit(at(l, i)) || digit(at(r, i))) {
		// Fractional runs after shared leading zeros compare digit by digit.
		return int(at(l, i)-'0') - int(at(r, i)-'0')
	}
	return int(at(l, i)) - int(at(r, i))
}
