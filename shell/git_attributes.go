package shell

import (
	"context"
	"errors"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// The diff attribute controls the binary test on a blob. Named drivers
// without a local configuration use Git's ordinary content test.
type gitDiffMode uint8

const (
	gitAutoDiff gitDiffMode = iota
	gitTextDiff
	gitBinaryDiff
)

func (m gitDiffMode) binary(data []byte) bool {
	return m == gitBinaryDiff || m == gitAutoDiff && gitBinary(data)
}

type gitDiffRule struct {
	pattern *regexp.Regexp
	mode    gitDiffMode
	hasDiff bool
	binary  bool // the binary macro is set after any explicit diff field
}

// Each invocation reads the attributes in its private worktree. Keep a
// per-directory cache for just that invocation, including absent files.
type gitDiffAttributes struct {
	repo  gitRepo
	rules map[string][]gitDiffRule
}

func (r gitRepo) diffAttributes() *gitDiffAttributes {
	return &gitDiffAttributes{repo: r, rules: make(map[string][]gitDiffRule)}
}

// The last applicable value of each attribute wins, starting with the
// nearest directory. Only the winning binary setting can expand to -diff.
func (a *gitDiffAttributes) mode(ctx context.Context, name string) (gitDiffMode, error) {
	binarySeen := false
	for dir := path.Dir(name); ; dir = path.Dir(dir) {
		rules, ok := a.rules[dir]
		if !ok {
			data, err := a.repo.attributeFile(ctx, dir)
			if err != nil {
				return gitAutoDiff, err
			}
			rules, err = gitDiffRules(ctx, data)
			if err != nil {
				return gitAutoDiff, err
			}
			a.rules[dir] = rules
		}
		if len(rules) > 0 {
			relative := patternBytes(strings.TrimPrefix(name, dir+"/"))
			for _, rule := range slices.Backward(rules) {
				if !rule.pattern.MatchString(relative) {
					continue
				}
				if !binarySeen && rule.binary {
					return gitBinaryDiff, nil
				}
				if rule.hasDiff {
					return rule.mode, nil
				}
				// -binary, !binary or a named value masks a previous
				// macro without masking an explicit diff assignment.
				binarySeen = true
			}
		}
		if dir == "." || dir == "/" {
			return gitAutoDiff, nil
		}
	}
}

// git diff, including --cached, prefers the working copy and falls back
// to the index. Never follow a link or consult another mount for attributes.
func (r gitRepo) attributeFile(ctx context.Context, dir string) ([]byte, error) {
	name := path.Join(r.root, dir, ".gitattributes")
	if r.root == "" || !r.owns(name) {
		return nil, nil
	}
	entry, err := r.call.FS.Stat(ctx, name)
	if err == nil && entry.Mode.IsRegular() {
		return r.call.FS.ReadFile(ctx, name)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
		return nil, err
	}
	if node, ok := r.call.FS.State.Index[name]; ok {
		if !node.Mode.IsRegular() {
			return nil, nil
		}
		file, err := r.nodeFile(node)
		return file.data, err
	}
	entry, err = r.call.FS.BaseStat(ctx, name)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !entry.Mode.IsRegular() {
		return nil, nil
	}
	return r.call.FS.BaseFile(ctx, name)
}

func gitDiffRules(ctx context.Context, data []byte) ([]gitDiffRule, error) {
	var rules []gitDiffRule
	for line := range strings.SplitSeq(strings.TrimPrefix(string(data), utf8BOM), "\n") {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line = strings.TrimLeft(line, " \t")
		if line == "" || line[0] == '#' || line[0] == '!' {
			continue
		}
		var pattern string
		if line[0] == '"' {
			quoted, err := strconv.QuotedPrefix(line)
			if err != nil {
				continue
			}
			pattern, err = strconv.Unquote(quoted)
			if err != nil {
				continue
			}
			line = line[len(quoted):]
		} else if i := strings.IndexAny(line, " \t"); i >= 0 {
			pattern, line = line[:i], line[i:]
		}
		if pattern == "" || strings.HasSuffix(pattern, "/") {
			continue
		}
		// Git recognizes macro declarations after unquoting the token.
		// A bare [attr] is still a one-character path pattern.
		if name, macro := strings.CutPrefix(pattern, "[attr]"); macro && name != "" {
			continue
		}
		var rule gitDiffRule
		hasBinary := false
		for field := range strings.FieldsSeq(line) {
			attr, _, valued := strings.Cut(field, "=")
			switch {
			case attr == "binary", attr == "-binary", attr == "!binary":
				hasBinary = true
				rule.binary = attr == "binary" && !valued
				continue
			case attr == "-diff":
				rule.mode = gitBinaryDiff
			case field == "diff":
				rule.mode = gitTextDiff
			case attr == "!diff", attr == "diff":
				rule.mode = gitAutoDiff
			default:
				continue
			}
			rule.hasDiff, rule.binary = true, false
		}
		if !rule.hasDiff && !hasBinary {
			continue
		}
		expr, err := gitIgnoreGlob(pattern)
		if err != nil {
			continue
		}
		if !strings.Contains(pattern, "/") {
			expr = "(?:.*/)?" + expr
		}
		if re, err := regexp.Compile("(?s)^" + expr + "$"); err == nil {
			rule.pattern = re
			rules = append(rules, rule)
		}
	}
	return rules, nil
}
