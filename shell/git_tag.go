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

// gitVersionCompare orders names as git's version:refname sort does.
// It returns a negative, zero or positive result.
func gitVersionCompare(l, r string) int {
	panic("TODO: reimplement from the documented rules")
}
