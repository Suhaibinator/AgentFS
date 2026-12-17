package shell

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

type ripgrepIgnoreError struct {
	err error
}

func (e *ripgrepIgnoreError) Error() string { return e.err.Error() }
func (e *ripgrepIgnoreError) Unwrap() error { return e.err }

// ignoreRule is one gitignore-style pattern from an ignore file in dir.
type ignoreRule struct {
	dir     string
	pattern *regexp.Regexp
	negate  bool
	dirOnly bool
}

// ignoreFileNames lists the ignore files ripgrep reads, from lowest to
// highest precedence. .gitignore applies only inside a Git repository.
var ignoreFileNames = [...]string{".gitignore", ".ignore", ".rgignore"}

// utf8BOM is the UTF-8 encoding of the byte order mark U+FEFF.
const utf8BOM = "\ufeff"

// ignoreRules holds the gitignore-style rules in effect within each loaded
// directory: those of its parent followed by its own. Later rules take
// precedence, so deeper files override. Ripgrep also gives precedence to
// different types of ignore files, independently of their depth.
type ignoreRules map[string][]ignoreRule

// extend records the rules in effect within dir given the rules of its own
// ignore files. The parent's rules must already be recorded if they apply.
func (s ignoreRules) extend(dir string, own []ignoreRule) {
	var rules []ignoreRule
	if dir != "/" {
		rules = append(rules, s[path.Dir(dir)]...)
	}
	s[dir] = append(rules, own...)
}

// excludes reports whether the rules in effect in the parent of the
// absolute path name exclude it.
func (s ignoreRules) excludes(name string, isDir bool) bool {
	return ignoredPath(s[path.Dir(name)], name, isDir)
}

// readIgnoreFile parses the ignore file described by entry in dir. Only
// regular files are read; a symlinked ignore file is reported as unsupported.
// A leading UTF-8 byte order mark, which some Windows tools write, is not part
// of the first pattern: Git skips one, and ripgrep 15, when ripgrep is set,
// skips any number of them.
func readIgnoreFile(ctx context.Context, filesystem *vfs.FS, dir string, entry scm.Entry, ripgrep bool) ([]ignoreRule, error) {
	filename := path.Join(dir, entry.Name)
	if entry.Mode.Type() == fs.ModeSymlink {
		return nil, fmt.Errorf("symlinked ignore file %q is unsupported", filename)
	}
	data, err := filesystem.ReadFile(ctx, filename)
	if err != nil {
		return nil, fmt.Errorf("cannot check ignore file %q: %w", filename, err)
	}
	content := strings.TrimPrefix(string(data), utf8BOM)
	if ripgrep {
		content = strings.TrimLeft(content, utf8BOM)
	}
	rules, err := parseIgnoreFile(dir, content)
	if err != nil {
		return nil, fmt.Errorf("cannot read ignore file %q: %w", filename, err)
	}
	return rules, nil
}

// isIgnoreFile reports whether entry is an ignore file to read: a regular
// file or a symlink, which readIgnoreFile rejects.
func isIgnoreFile(entry scm.Entry) bool {
	return entry.Mode.IsRegular() || entry.Mode.Type() == fs.ModeSymlink
}

// ripgrepIgnoreReadDir lists directories for a ripgrep traversal of target
// and leaves out entries that ignore files in the directory or its parents
// exclude. An explicit file argument never calls this reader.
func ripgrepIgnoreReadDir(filesystem *vfs.FS, target string, options *textSearch) func(context.Context, string) ([]scm.Entry, error) {
	gitDirs := make(map[string]bool)
	type families [len(ignoreFileNames)][]ignoreRule
	rules := make(map[string]families)
	load := func(ctx context.Context, dir string, entries []scm.Entry) error {
		if options.noIgnore {
			return nil
		}
		_, _, mounted := filesystem.MountFor(dir)
		byName := make(map[string]scm.Entry, len(entries))
		for _, entry := range entries {
			byName[entry.Name] = entry
			if entry.Name == ".git" && (entry.Mode.IsDir() || entry.Mode.IsRegular()) {
				gitDirs[dir] = true
			}
		}
		var inherited families
		if dir != "/" {
			inherited = rules[path.Dir(dir)]
		}
		for index, name := range ignoreFileNames {
			if name == ".gitignore" && options.noVCS || name != ".gitignore" && options.noDot {
				continue
			}
			entry, ok := byName[name]
			if !ok || !isIgnoreFile(entry) {
				continue
			}
			if name == ".gitignore" {
				isRepo := mounted || options.noRequireGit
				for parent := dir; !isRepo; parent = path.Dir(parent) {
					isRepo = gitDirs[parent]
					if parent == "/" {
						break
					}
				}
				if !isRepo {
					continue
				}
			}
			parsed, err := readIgnoreFile(ctx, filesystem, dir, entry, true)
			if err != nil {
				return &ripgrepIgnoreError{fmt.Errorf("%w. Use rg --no-ignore to search without ignore rules", err)}
			}
			if len(parsed) > 0 {
				inherited[index] = slices.Concat(inherited[index], parsed)
			}
		}
		rules[dir] = inherited
		return nil
	}
	root := filesystem.Abs(target)
	return func(ctx context.Context, dir string) ([]scm.Entry, error) {
		entries, err := filesystem.ReadDir(ctx, dir)
		if err != nil {
			return nil, err
		}
		abs := filesystem.Abs(dir)
		if abs == root && !options.noIgnore && !options.noParent {
			// Ignore files in the parents of the search root also apply.
			var ancestors []string
			for parent := abs; parent != "/"; {
				parent = path.Dir(parent)
				ancestors = append(ancestors, parent)
			}
			for _, parent := range slices.Backward(ancestors) {
				parentEntries, err := filesystem.ReadDir(ctx, parent)
				if err != nil {
					return nil, &ripgrepIgnoreError{fmt.Errorf("cannot check ignore files in %q: %w. Use rg --no-ignore to search without ignore rules", parent, err)}
				}
				if err := load(ctx, parent, parentEntries); err != nil {
					return nil, err
				}
			}
		}
		if err := load(ctx, abs, entries); err != nil {
			return nil, err
		}
		effective := rules[abs]
		kept := entries[:0]
		for _, entry := range entries {
			name := path.Join(abs, entry.Name)
			if options.visible(filesystem.State.Cwd, name, entry.Mode.IsDir(), effective[:]) {
				kept = append(kept, entry)
			}
		}
		if options.reverse {
			slices.Reverse(kept)
		}
		return kept, nil
	}
}

// ignoredPath applies gitignore precedence: the last matching rule wins.
func ignoredPath(rules []ignoreRule, name string, isDir bool) bool {
	ignored, _ := ignoreDecision(rules, name, isDir)
	return ignored
}

// A matching inclusion is distinct from having no rule: it takes precedence
// over any exclusion from a lower-priority type of ignore file.
func ignoreDecision(rules []ignoreRule, name string, isDir bool) (ignored, matched bool) {
	for _, rule := range slices.Backward(rules) {
		if rule.dirOnly && !isDir {
			continue
		}
		relative, ok := strings.CutPrefix(name, strings.TrimSuffix(rule.dir, "/")+"/")
		if ok && rule.pattern.MatchString(relative) {
			return !rule.negate, true
		}
	}
	return false, false
}

// parseIgnoreFile reads gitignore syntax: comments, negation with !, a
// trailing / for directories, and globs anchored to the file's directory
// when they contain a slash before their end.
func parseIgnoreFile(dir, content string) ([]ignoreRule, error) {
	var rules []ignoreRule
	for line := range strings.SplitSeq(content, "\n") {
		line = strings.TrimSuffix(line, "\r")
		// Trailing spaces are ignored unless escaped with a backslash.
		for strings.HasSuffix(line, " ") && !strings.HasSuffix(line, "\\ ") {
			line = line[:len(line)-1]
		}
		if line == "" || line[0] == '#' {
			continue
		}
		rule := ignoreRule{dir: dir}
		if line[0] == '!' {
			rule.negate, line = true, line[1:]
		} else if line[0] == '\\' && len(line) > 1 && (line[1] == '#' || line[1] == '!') {
			line = line[1:]
		}
		if before, ok := strings.CutSuffix(line, "/"); ok {
			rule.dirOnly, line = true, before
		}
		if line == "" {
			continue
		}
		anchored := strings.Contains(line, "/")
		expression, err := ignoreGlob(strings.TrimPrefix(line, "/"))
		if err != nil {
			return nil, err
		}
		if !anchored {
			expression = "(?:.*/)?" + expression
		}
		if rule.pattern, err = regexp.Compile("^" + expression + "$"); err != nil {
			return nil, err
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

// ignoreGlob translates a gitignore glob into a Go regular expression that
// matches a slash-separated relative path.
func ignoreGlob(glob string) (string, error) {
	var out strings.Builder
	for i := 0; i < len(glob); i++ {
		c := glob[i]
		switch {
		case strings.HasPrefix(glob[i:], "**/") && (i == 0 || glob[i-1] == '/'):
			out.WriteString("(?:.*/)?")
			i += 2
		case glob[i:] == "**" && (i == 0 || glob[i-1] == '/'):
			out.WriteString(".*")
			i++
		case c == '*':
			out.WriteString("[^/]*")
		case c == '?':
			out.WriteString("[^/]")
		case c == '[':
			end, ok := posixBracketEnd(glob, i)
			if !ok {
				out.WriteString(`\[`)
				continue
			}
			body := glob[i+1 : end-1]
			if strings.HasPrefix(body, "!") {
				body = "^" + body[1:]
			}
			class, _, err := posixBracket("["+body+"]", 0, false)
			if err != nil {
				return "", err
			}
			out.WriteString(class)
			i = end - 1
		case c == '\\' && i+1 < len(glob):
			i++
			_, size := utf8.DecodeRuneInString(glob[i:])
			out.WriteString(regexp.QuoteMeta(glob[i : i+size]))
			i += size - 1
		default:
			_, size := utf8.DecodeRuneInString(glob[i:])
			out.WriteString(regexp.QuoteMeta(glob[i : i+size]))
			i += size - 1
		}
	}
	return out.String(), nil
}
