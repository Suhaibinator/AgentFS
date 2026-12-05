package shell

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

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
var ignoreFileNames = []string{".gitignore", ".ignore", ".rgignore"}

// ripgrepIgnoreReadDir lists directories for a ripgrep traversal of target
// and leaves out entries that ignore files in the directory or its parents
// exclude. An explicit file argument never calls this reader.
func ripgrepIgnoreReadDir(filesystem *vfs.FS, target string) func(context.Context, string) ([]scm.Entry, error) {
	gitDirs := make(map[string]bool)
	// rules holds the rules in effect within each listed directory. Rules
	// from deeper directories and higher-precedence files come later.
	rules := make(map[string][]ignoreRule)
	load := func(ctx context.Context, dir string, entries []scm.Entry) error {
		_, _, mounted := filesystem.MountFor(dir)
		byName := make(map[string]scm.Entry, len(entries))
		for _, entry := range entries {
			byName[entry.Name] = entry
			if entry.Name == ".git" && (entry.Mode.IsDir() || entry.Mode.IsRegular()) {
				gitDirs[dir] = true
			}
		}
		var own []ignoreRule
		if dir != "/" {
			own = append(own, rules[path.Dir(dir)]...)
		}
		for _, name := range ignoreFileNames {
			entry, ok := byName[name]
			if !ok {
				continue
			}
			isLink := entry.Mode.Type() == fs.ModeSymlink
			if !entry.Mode.IsRegular() && !isLink {
				continue
			}
			if name == ".gitignore" {
				isRepo := mounted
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
			filename := path.Join(dir, name)
			if isLink {
				return &ripgrepIgnoreError{fmt.Errorf("symlinked ignore file %q is unsupported. Use rg --no-ignore to search without ignore rules", filename)}
			}
			data, err := filesystem.ReadFile(ctx, filename)
			if err != nil {
				return &ripgrepIgnoreError{fmt.Errorf("cannot check ignore file %q: %w. Use rg --no-ignore to search without ignore rules", filename, err)}
			}
			parsed, err := parseIgnoreFile(dir, string(data))
			if err != nil {
				return &ripgrepIgnoreError{fmt.Errorf("cannot read ignore file %q: %w. Use rg --no-ignore to search without ignore rules", filename, err)}
			}
			own = append(own, parsed...)
		}
		rules[dir] = own
		return nil
	}
	root := filesystem.Abs(target)
	return func(ctx context.Context, dir string) ([]scm.Entry, error) {
		entries, err := filesystem.ReadDir(ctx, dir)
		if err != nil {
			return nil, err
		}
		abs := filesystem.Abs(dir)
		if abs == root {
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
		applicable := rules[abs]
		if len(applicable) == 0 {
			return entries, nil
		}
		kept := make([]scm.Entry, 0, len(entries))
		for _, entry := range entries {
			if !ignoredPath(applicable, path.Join(abs, entry.Name), entry.Mode.IsDir()) {
				kept = append(kept, entry)
			}
		}
		return kept, nil
	}
}

// ignoredPath applies gitignore precedence: the last matching rule wins.
func ignoredPath(rules []ignoreRule, name string, isDir bool) bool {
	for _, rule := range slices.Backward(rules) {

		if rule.dirOnly && !isDir {
			continue
		}
		relative, ok := strings.CutPrefix(name, strings.TrimSuffix(rule.dir, "/")+"/")
		if ok && rule.pattern.MatchString(relative) {
			return !rule.negate
		}
	}
	return false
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
			out.WriteString(regexp.QuoteMeta(string(glob[i])))
		default:
			out.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	return out.String(), nil
}
