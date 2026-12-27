package shell

import (
	"context"
	"errors"
	"fmt"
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
	fields  []gitAttribute
}

// Unspecified and named values both mask earlier assignments without
// expanding a macro or forcing a particular diff mode.
type gitAttribute struct {
	name       string
	set, unset bool
}

// Each invocation reads the attributes in its private worktree. Keep a
// per-directory cache for just that invocation, including absent files.
type gitDiffAttributes struct {
	repo   gitRepo
	rules  map[string][]gitDiffRule
	macros map[string][]gitAttribute
}

func (r gitRepo) diffAttributes() *gitDiffAttributes {
	return &gitDiffAttributes{
		repo:   r,
		rules:  make(map[string][]gitDiffRule),
		macros: map[string][]gitAttribute{"binary": {{name: "diff", unset: true}}},
	}
}

func (a *gitDiffAttributes) load(ctx context.Context, dir string) error {
	if _, ok := a.rules[dir]; ok {
		return nil
	}
	data, err := a.repo.attributeFile(ctx, dir)
	if err != nil {
		return err
	}
	rules, err := a.parse(ctx, dir, data)
	if err != nil {
		return err
	}
	a.rules[dir] = rules
	return nil
}

// A set macro expands in place. Marking it before expansion handles
// cycles as well as later assignments that mask it. An explicit !diff
// or a named driver selects the default mode and ends the search.
func (a *gitDiffAttributes) resolve(fields []gitAttribute, seen map[string]bool) (gitDiffMode, bool) {
	for pending := slices.Clone(fields); len(pending) > 0; {
		field := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if field.name == "diff" {
			switch {
			case field.set:
				return gitTextDiff, true
			case field.unset:
				return gitBinaryDiff, true
			default:
				return gitAutoDiff, true
			}
		}
		if macro, ok := a.macros[field.name]; ok && !seen[field.name] {
			seen[field.name] = true
			if field.set {
				pending = append(pending, macro...)
			}
		}
	}
	return gitAutoDiff, false
}

// The last applicable value of each attribute wins, starting with the
// nearest directory.
func (a *gitDiffAttributes) mode(ctx context.Context, name string) (gitDiffMode, error) {
	// Only the root attributes file may define macros. A declaration can
	// follow a rule using it, including a rule in a nested directory.
	if err := a.load(ctx, "."); err != nil {
		return gitAutoDiff, err
	}
	seen := make(map[string]bool)
	for dir := path.Dir(name); ; dir = path.Dir(dir) {
		if err := a.load(ctx, dir); err != nil {
			return gitAutoDiff, err
		}
		if rules := a.rules[dir]; len(rules) > 0 {
			relative := patternBytes(strings.TrimPrefix(name, dir+"/"))
			for _, rule := range slices.Backward(rules) {
				if !rule.pattern.MatchString(relative) {
					continue
				}
				if mode, found := a.resolve(rule.fields, seen); found {
					return mode, nil
				}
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

var gitAttributeName = regexp.MustCompile(`^[A-Za-z0-9._][A-Za-z0-9._-]*$`)

func (a *gitDiffAttributes) parse(ctx context.Context, dir string, data []byte) ([]gitDiffRule, error) {
	// Git splits on ASCII space, tab and carriage return within a line.
	// A nonbreaking space can be part of a pattern or attribute value.
	const spaces = " \t\r"
	var rules []gitDiffRule
	lineNumber := 0
	warn := func(message string) error {
		if a.repo.call.Stderr == nil {
			return nil
		}
		return writeText(a.repo.call.Stderr, fmt.Sprintf("%s: %s:%d\n", message, path.Join(dir, ".gitattributes"), lineNumber))
	}
lines:
	for line := range strings.SplitSeq(strings.TrimPrefix(string(data), utf8BOM), "\n") {
		lineNumber++
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line = strings.TrimLeft(strings.TrimSuffix(line, "\r"), spaces)
		if line == "" || line[0] == '#' || line[0] == '!' {
			continue
		}
		raw := line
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
		} else {
			i := strings.IndexAny(line, spaces)
			if i < 0 {
				i = len(line)
			}
			pattern, line = line[:i], line[i:]
		}
		if pattern == "" || strings.HasSuffix(pattern, "/") {
			continue
		}
		// Git recognizes macro declarations after unquoting the token.
		// A bare [attr] is still a one-character path pattern.
		macro, declaration := strings.CutPrefix(pattern, "[attr]")
		if declaration && macro != "" {
			if dir != "." {
				if err := warn(raw + " not allowed"); err != nil {
					return nil, err
				}
				continue
			}
			if !gitAttributeName.MatchString(macro) {
				if err := warn(macro + " is not a valid attribute name"); err != nil {
					return nil, err
				}
				continue
			}
		}
		var fields []gitAttribute
		for field := range strings.FieldsFuncSeq(line, func(r rune) bool { return strings.ContainsRune(spaces, r) }) {
			name, _, valued := strings.Cut(field, "=")
			attr := gitAttribute{name: name, set: !valued}
			if strings.HasPrefix(name, "-") || strings.HasPrefix(name, "!") {
				attr = gitAttribute{name: name[1:], unset: name[0] == '-'}
			}
			// One invalid field (including a trailing #) invalidates the
			// whole line. Keep the previous rule or macro definition.
			if !gitAttributeName.MatchString(attr.name) {
				if err := warn(attr.name + " is not a valid attribute name"); err != nil {
					return nil, err
				}
				continue lines
			}
			fields = append(fields, attr)
		}
		if declaration && macro != "" {
			a.macros[macro] = fields
			continue
		}
		if len(fields) == 0 {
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
			rules = append(rules, gitDiffRule{pattern: re, fields: fields})
		}
	}
	return rules, nil
}
