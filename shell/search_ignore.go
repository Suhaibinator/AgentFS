package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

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

// excludes applies Git's byte-oriented patterns. Keep the directory cache
// keyed by unmodified paths and convert once for all matching rules.
func (s ignoreRules) excludes(name string, isDir bool) bool {
	rules := s[path.Dir(name)]
	if len(rules) == 0 {
		return false
	}
	ignored, _ := ignoreDecision(rules, patternBytes(name), isDir)
	return ignored
}

// Ripgrep keeps valid rules when a file also contains malformed globs.
// Report all diagnostics for one file together, with a single rg prefix.
func (o *textSearch) ignoreRules(dir, display, content string, fold, parent bool) ([]ignoreRule, error) {
	var warnings strings.Builder
	rules := parseIgnoreFile(dir, content, fold, func(line int, pattern string, problem error) {
		if warnings.Len() != 0 {
			warnings.WriteByte('\n')
		}
		fmt.Fprintf(&warnings, "%s: line %d: error parsing glob '%s': %s", display, line, pattern, problem)
	})
	if warnings.Len() != 0 {
		// Two operands can share a physical ancestor via a directory link.
		// Ripgrep reports that parent's malformed file only once.
		if parent && len(o.paths) > 1 {
			if o.warnedParents[display] {
				return rules, nil
			}
			if o.warnedParents == nil {
				o.warnedParents = make(map[string]bool)
			}
			o.warnedParents[display] = true
		}
		return rules, o.ignoreDiagnostic(warnings.String(), parent)
	}
	return rules, nil
}

// isIgnoreFile reports whether entry is an ignore file to read: a regular
// file or a symlink.
func isIgnoreFile(entry scm.Entry) bool {
	return entry.Mode.IsRegular() || entry.Mode.Type() == fs.ModeSymlink
}

// Ripgrep skips inaccessible parent files, diagnostic-only ignore files
// and repository markers.
// Match local path errors directly so wrapped provider failures propagate.
func inaccessibleIgnorePath(err error) bool {
	if e, ok := err.(*fs.PathError); ok {
		err = e.Err
	}
	switch err {
	case fs.ErrNotExist, fs.ErrPermission, syscall.ELOOP, syscall.EISDIR, syscall.ENOTDIR, syscall.ENAMETOOLONG:
		return true
	}
	return false
}

// VFS ReadDir sorts entries by name. Only a few fixed names matter to rg.
func lookupIgnoreEntry(entries []scm.Entry, name string) (scm.Entry, bool) {
	i, found := slices.BinarySearchFunc(entries, name, func(entry scm.Entry, name string) int {
		return strings.Compare(entry.Name, name)
	})
	if !found {
		return scm.Entry{}, false
	}
	return entries[i], true
}

// A .git file or directory starts a repository. Only a directory supplies
// info/exclude. Resolve a linked marker through the same VFS as the walk.
func (o *textSearch) gitMarker(ctx context.Context, filesystem *vfs.FS, dir string, entries []scm.Entry) (found bool, gitDir string, err error) {
	if o.noVCS || o.noRequireGit && o.noExclude {
		return false, "", nil
	}
	git, ok := lookupIgnoreEntry(entries, ".git")
	if !ok {
		return false, "", nil
	}
	name := path.Join(dir, ".git")
	if git.Mode.Type() == fs.ModeSymlink {
		name, git, err = resolveTextPath(ctx, filesystem, name)
		if err != nil {
			if inaccessibleIgnorePath(err) {
				return false, "", ctx.Err()
			}
			return false, "", err
		}
	}
	if git.Mode.IsDir() {
		return true, name, nil
	}
	return git.Mode.IsRegular(), "", nil
}

// Command-line ignore files have lower precedence than repository rules.
// Their patterns are relative to the current working directory, including
// when a file is stored elsewhere. --no-ignore-files disables only these.
func (o *textSearch) loadIgnoreFiles(ctx context.Context, c *Call) error {
	if o.noFiles {
		return nil
	}
	for _, name := range o.ignoreFiles {
		data, err := readTextFile(ctx, c.FS, name)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !errors.Is(err, fs.ErrNotExist) {
				return searchDiagnostic(true, false, name, err)
			}
			if err := o.ignoreDiagnostic(searchDiagnostic(true, false, name, err).Error(), false); err != nil {
				return err
			}
			continue
		}
		rules, err := o.ignoreRules(c.FS.State.Cwd, name, string(data), false, false)
		if err != nil {
			return err
		}
		o.extraRules = append(o.extraRules, rules...)
	}
	return nil
}

// ripgrepIgnoreReadDir lists directories for a ripgrep traversal of target
// and leaves out entries that ignore files in the directory or its parents
// exclude. An explicit file argument never calls this reader.
func ripgrepIgnoreReadDir(filesystem *vfs.FS, target, actual string, options *textSearch) func(context.Context, string, string) ([]scm.Entry, error) {
	gitDirs := make(map[string]bool)
	skipImplicit := options.noDot && options.noVCS
	// Automatic rules from lowest to highest priority: Git exclusions,
	// .gitignore, .ignore and .rgignore.
	type families [1 + len(ignoreFileNames)][]ignoreRule
	rules := make(map[string]families)
	load := func(ctx context.Context, dir, resolved, display string, entries []scm.Entry, parent bool) error {
		if skipImplicit {
			return nil
		}
		hasGit, gitDir, err := options.gitMarker(ctx, filesystem, resolved, entries)
		if err != nil {
			return err
		}
		if hasGit {
			gitDirs[dir] = true
		}
		// With --no-ignore-parent ripgrep still checks ancestor files
		// for errors, even a .gitignore outside a repository.
		skipParentRules := parent && options.noParent
		read := func(name string, diagnosticsOnly bool) ([]byte, error) {
			data, err := readTextFile(ctx, filesystem, name)
			if (parent || diagnosticsOnly) && err != nil && inaccessibleIgnorePath(err) {
				return nil, ctx.Err()
			}
			return data, err
		}
		var inherited families
		if dir != "/" {
			inherited = rules[path.Dir(dir)]
		}
		// A nested repository starts new Git exclusions and .gitignore
		// rules. The two dot-file families still inherit across its root.
		if hasGit && !options.noRequireGit {
			inherited[0], inherited[1] = nil, nil
		}
		if gitDir != "" && !options.noExclude {
			data, err := read(path.Join(gitDir, "info/exclude"), skipParentRules)
			if err != nil && (parent || !errors.Is(err, fs.ErrNotExist)) {
				return err
			}
			if len(data) > 0 {
				parsed, err := options.ignoreRules(dir, strings.TrimSuffix(display, "/")+"/.git/info/exclude", string(data), options.foldIgnore, parent)
				if err != nil {
					return err
				}
				inherited[0] = slices.Concat(inherited[0], parsed)
			}
		}
		for index, name := range ignoreFileNames {
			if name == ".gitignore" && options.noVCS || name != ".gitignore" && options.noDot {
				continue
			}
			entry, ok := lookupIgnoreEntry(entries, name)
			if !ok || !isIgnoreFile(entry) {
				continue
			}
			// Outside Git, rg still parses .gitignore for diagnostics.
			diagnosticsOnly := skipParentRules
			if name == ".gitignore" && !diagnosticsOnly {
				_, _, mounted := filesystem.MountFor(dir)
				isRepo := mounted || options.noRequireGit
				for parent := dir; !isRepo; parent = path.Dir(parent) {
					isRepo = gitDirs[parent]
					if parent == "/" {
						break
					}
				}
				diagnosticsOnly = !isRepo
			}
			data, err := read(path.Join(resolved, name), diagnosticsOnly)
			if err != nil {
				return err
			}
			// Ripgrep 15 strips leading UTF-8 byte order marks.
			content := strings.TrimLeft(string(data), utf8BOM)
			parsed, err := options.ignoreRules(dir, strings.TrimSuffix(display, "/")+"/"+name, content, options.foldIgnore, parent)
			if err != nil {
				return err
			}
			if !diagnosticsOnly && len(parsed) > 0 {
				inherited[1+index] = slices.Concat(inherited[1+index], parsed)
			}
		}
		if !skipParentRules {
			rules[dir] = inherited
		}
		return nil
	}
	root := filesystem.Abs(actual)
	hasOverrides := len(options.globs.rules) != 0 || len(options.extraRules) != 0
	return func(ctx context.Context, dir, resolved string) ([]scm.Entry, error) {
		entries, err := filesystem.ReadDir(ctx, resolved)
		if err != nil {
			return nil, err
		}
		// Resolve only the operand for automatic rules. A link followed
		// later by -L inherits the rules along the path we walked to it.
		logicalDir := filesystem.Abs(dir)
		abs := logicalDir
		if target != actual {
			abs = path.Join(root, strings.TrimPrefix(dir, target))
		}
		// Git discovery needs the ancestors even when their rules don't apply.
		if abs == root && !skipImplicit && (!options.noParent || !options.noVCS) {
			var ancestors []string
			for parent := root; parent != "/"; {
				parent = path.Dir(parent)
				ancestors = append(ancestors, parent)
			}
			for _, parent := range slices.Backward(ancestors) {
				parentEntries, err := filesystem.ReadDir(ctx, parent)
				if err != nil {
					return nil, err
				}
				if err := load(ctx, parent, parent, parent, parentEntries, true); err != nil {
					return nil, err
				}
			}
		}
		resolvedAbs := logicalDir
		if dir != resolved {
			resolvedAbs = filesystem.Abs(resolved)
		}
		if err := load(ctx, abs, resolvedAbs, dir, entries, false); err != nil {
			return nil, err
		}
		effective := rules[abs]
		// Hidden and file type checks need only the basename.
		needsPath := hasOverrides || slices.ContainsFunc(effective[:], func(family []ignoreRule) bool {
			return len(family) != 0
		})
		useAlias := hasOverrides && abs != logicalDir
		kept := entries[:0]
		for _, entry := range entries {
			name := entry.Name
			if needsPath {
				name = path.Join(abs, name)
			}
			logical := name
			if useAlias {
				logical = path.Join(logicalDir, entry.Name)
			}
			if options.visible(filesystem.State.Cwd, logical, name, entry.Mode.IsDir(), effective[:]) {
				kept = append(kept, entry)
			}
		}
		return kept, nil
	}
}

// The last matching rule wins.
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

// Ripgrep uses ignore-file syntax for -g overrides too. Preserve the
// spelling before removing ! and / for diagnostics.
func splitIgnoreLine(line string, ripgrep bool) (display, pattern string, negate, dirOnly bool) {
	if ripgrep {
		if !strings.HasSuffix(line, "\\ ") {
			line = strings.TrimRightFunc(line, unicode.IsSpace)
		}
	} else if trimmed := strings.TrimRight(line, " "); len(trimmed) != len(line) {
		// Git pairs escaped backslashes before checking whether the
		// first trailing space was escaped.
		slashes := len(trimmed) - len(strings.TrimRight(trimmed, "\\"))
		if slashes%2 == 1 {
			line = line[:len(trimmed)+1]
		} else {
			line = trimmed
		}
	}
	if line == "" || line[0] == '#' {
		return "", "", false, false
	}
	pattern, negate = strings.CutPrefix(line, "!")
	// Git counts the escape as the first metacharacter when deciding
	// whether a later ** can cross directories. Leave it for ignoreGlob.
	if ripgrep && len(line) > 1 && line[0] == '\\' && (line[1] == '#' || line[1] == '!') {
		pattern = line[1:]
	}
	pattern, dirOnly = strings.CutSuffix(pattern, "/")
	if ripgrep && dirOnly {
		pattern = strings.TrimSuffix(pattern, "\\")
	}
	if ripgrep && line == "!" {
		// The empty negated pattern matches every basename.
		pattern = "**"
	}
	return line, pattern, negate, dirOnly
}

// parseIgnoreFile anchors patterns containing a slash before their end
// to the file's directory.
// Git skips invalid rules silently. Ripgrep also accepts brace alternatives
// and reports each malformed rule via warn.
func parseIgnoreFile(dir, content string, fold bool, warn func(int, string, error)) []ignoreRule {
	translate := gitIgnoreGlob
	if warn != nil {
		translate = ripgrepPathGlob
	}
	dir = patternBytes(dir)
	number := 0
	var rules []ignoreRule
	for line := range strings.SplitSeq(content, "\n") {
		number++
		display, pattern, negate, dirOnly := splitIgnoreLine(strings.TrimSuffix(line, "\r"), warn != nil)
		if pattern == "" {
			continue
		}
		rule := ignoreRule{dir: dir, negate: negate, dirOnly: dirOnly}
		anchored := strings.Contains(pattern, "/")
		expression, err := translate(pattern)
		if err != nil {
			if warn != nil {
				warn(number, display, err)
			}
			continue
		}
		if !anchored {
			expression = "(?:.*/)?" + expression
		}
		flags := "(?s)"
		if fold {
			flags = "(?si)"
		}
		if rule.pattern, err = regexp.Compile(flags + "^" + expression + "$"); err != nil {
			if warn != nil {
				warn(number, display, errors.New("invalid glob"))
			}
			continue
		}
		rules = append(rules, rule)
	}
	return rules
}

func gitIgnoreGlob(glob string) (string, error) {
	return ignoreGlob(patternBytes(glob), posixDialect{gitWildmatch: true, shellBracketEscapes: true})
}

// Git never matches a directory separator with a bracket expression,
// including a negated class or a range that happens to span '/'.
func gitIgnoreBracket(glob string, start int, dialect posixDialect) (string, int, error) {
	class, next, err := posixBracketDialect(glob, start, dialect)
	if err != nil {
		return "", 0, err
	}
	if strings.HasPrefix(class, "[^") {
		return "[^/" + class[2:], next, nil
	}
	parsed, err := syntax.Parse(class, syntax.Perl)
	if err != nil {
		return "", 0, err
	}
	if !classContains(parsed, '/') {
		return class, next, nil
	}
	if parsed.Op == syntax.OpLiteral {
		return "", 0, errors.New("bracket expression matches only a directory separator")
	}
	return bracketWithout(parsed.Rune, false, '/'), next, nil
}

// ignoreGlob translates a gitignore-style glob into a Go regular expression that
// matches a slash-separated relative path.
func ignoreGlob(glob string, dialect posixDialect) (string, error) {
	// Git compares the literal prefix of a path pattern before invoking
	// wildmatch. A run of stars there starts the remaining pattern, even
	// in e.g. dir/sub**/file. Basename-only rules never span directories.
	firstMeta := -1
	if dialect.gitWildmatch && strings.Contains(glob, "/") {
		glob = strings.TrimPrefix(glob, "/")
		firstMeta = strings.IndexAny(glob, "\\*?[")
	}
	var out bytes.Buffer
	// Ripgrep supports brace alternatives. Keep them in one expression
	// so adjacent groups never expand into a product of patterns. Track
	// output offsets so even an empty nested group can be dropped.
	const open = "(?:"
	type group struct{ start, part int }
	var groups []group
	branch, prefixEnd := 0, -1
	for i := 0; i < len(glob); i++ {
		c := glob[i]
		switch {
		case c == '*':
			start := i
			for i+1 < len(glob) && glob[i+1] == '*' {
				i++
			}
			boundary := start == branch || start == firstMeta || glob[start-1] == '/'
			recursive := boundary && (i == start+1 || dialect.gitWildmatch && i > start)
			rest := glob[i+1:]
			endBranch := len(groups) > 0 && rest != "" && (rest[0] == ',' || rest[0] == '}')
			switch {
			// Inside braces a bare ** is an ordinary wildcard. An
			// initial **/ absorbs further ** components in the prefix.
			case recursive && endBranch && start == prefixEnd:
				continue
			case recursive && (rest == "" || endBranch && start != branch):
				out.WriteString(".*")
			case recursive && strings.HasPrefix(rest, "/"):
				if start != prefixEnd {
					out.WriteString("(?:.*/)?")
				}
				i++
				if len(groups) > 0 && (start == branch || start == prefixEnd) {
					prefixEnd = i + 1
				}
			case recursive && dialect.gitWildmatch && strings.HasPrefix(rest, "\\/"):
				out.WriteString(".*")
			default:
				out.WriteString("[^/]*")
			}
		case c == '?':
			out.WriteString("[^/]")
		case c == '[' && dialect.gitWildmatch:
			class, end, err := gitIgnoreBracket(glob, i, dialect)
			if err != nil {
				return "", err
			}
			out.WriteString(class)
			i = end - 1
		case c == '[':
			end, err := ripgrepClass(&out, glob, i)
			if err != nil {
				return "", err
			}
			i = end - 1
		case c == '{' && !dialect.gitWildmatch:
			out.WriteString(open)
			groups = append(groups, group{out.Len(), out.Len()})
			branch = i + 1
		case c == ',' && len(groups) > 0:
			g := &groups[len(groups)-1]
			if out.Len() != g.part {
				out.WriteByte('|')
				g.part = out.Len()
			}
			branch = i + 1
		case c == '}' && !dialect.gitWildmatch:
			if len(groups) == 0 {
				return "", errors.New("unopened alternate group; missing '{' (maybe escape '}' with '[}]'?)")
			}
			g := groups[len(groups)-1]
			groups = groups[:len(groups)-1]
			if out.Len() == g.start {
				out.Truncate(g.start - len(open))
				continue
			}
			if out.Len() == g.part {
				out.Truncate(g.part - 1) // trailing separator
			}
			out.WriteByte(')')
		case c == '\\' && i+1 < len(glob):
			i++
			_, size := utf8.DecodeRuneInString(glob[i:])
			out.WriteString(regexp.QuoteMeta(glob[i : i+size]))
			i += size - 1
		case c == '\\':
			return "", errors.New("dangling '\\'")
		default:
			_, size := utf8.DecodeRuneInString(glob[i:])
			out.WriteString(regexp.QuoteMeta(glob[i : i+size]))
			i += size - 1
		}
	}
	if len(groups) > 0 {
		return "", errors.New("unclosed alternate group; missing '}' (maybe escape '{' with '[{]'?)")
	}
	return out.String(), nil
}
