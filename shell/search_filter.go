package shell

import (
	"bytes"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

type fileRule struct {
	pattern *regexp.Regexp
	include bool
	dirOnly bool
}

type fileRules struct {
	rules       []fileRule
	hasIncludes bool
}

// decide returns a definitive match or exclusion, or no decision. Positive
// globs restrict files, but directories can still contain matching children.
func (r fileRules) decide(name string, dir bool) (include, decided bool) {
	for _, g := range slices.Backward(r.rules) {
		if (!g.dirOnly || dir) && g.pattern.MatchString(name) {
			return g.include, true
		}
	}
	return false, !dir && r.hasIncludes
}

func (r *fileRules) add(glob string, fold bool) error {
	display, pattern, negate, dirOnly := splitIgnoreLine(glob, true)
	if display == "" {
		return nil
	}
	include := !negate
	anchored := strings.Contains(pattern, "/")
	expr, err := ripgrepPathGlob(pattern)
	if err != nil {
		return fmt.Errorf("error parsing glob '%s': %w", display, err)
	}
	if !anchored {
		expr = "(?:.*/)?" + expr
	}
	flags := "(?s)"
	if fold {
		flags = "(?si)"
	}
	re, err := regexp.Compile(flags + "^" + expr + "$")
	if err != nil {
		return fmt.Errorf("error parsing glob '%s': %w", display, err)
	}
	r.rules = append(r.rules, fileRule{pattern: re, include: include, dirOnly: dirOnly})
	r.hasIncludes = r.hasIncludes || include
	return nil
}

// Ripgrep validates range endpoints as characters, then matches the path
// as bytes. Keep the original characters in reversed-range diagnostics.
func ripgrepPathGlob(pattern string) (string, error) {
	expr, err := ignoreGlob(strings.TrimPrefix(pattern, "/"), posixDialect{})
	return patternBytes(expr), err
}

// Globset has no nested POSIX classes or escapes inside a class. A ']'
// is literal only as the first member, after any negation. Copy UTF-8
// literals now so the completed expression can be encoded for byte matching.
func ripgrepClass(out *bytes.Buffer, glob string, start int) (int, error) {
	i := start + 1
	out.WriteByte('[')
	if i < len(glob) && (glob[i] == '!' || glob[i] == '^') {
		out.WriteByte('^')
		i++
	}
	member := func(r rune) {
		if strings.ContainsRune(`\^-[]`, r) {
			out.WriteByte('\\')
		}
		out.WriteRune(r)
	}
	for first := true; i < len(glob); first = false {
		if !first && glob[i] == ']' {
			out.WriteByte(']')
			return i + 1, nil
		}
		low, size := utf8.DecodeRuneInString(glob[i:])
		i += size
		high := low
		// A chained range such as a-c-b replaces the high endpoint.
		for i+1 < len(glob) && glob[i] == '-' && glob[i+1] != ']' {
			high, size = utf8.DecodeRuneInString(glob[i+1:])
			if low > high {
				return 0, fmt.Errorf("invalid range; '%c' > '%c'", low, high)
			}
			i += 1 + size
		}
		member(low)
		if high != low {
			out.WriteByte('-')
			member(high)
		}
	}
	return 0, fmt.Errorf("unclosed character class; missing ']'")
}

// Glob overrides take priority over ignore files. A type can whitelist a
// dotfile, but cannot restore a file excluded by an ignore rule.
func (o *textSearch) visible(cwd, logical, name string, dir bool, families [][]ignoreRule) bool {
	if len(o.globs.rules) != 0 {
		relative := strings.TrimPrefix(logical, strings.TrimSuffix(cwd, "/")+"/")
		if include, decided := o.globs.decide(patternBytes(relative), dir); decided {
			return include
		}
	}
	whitelist := false
	var encoded string
	for _, family := range slices.Backward(families) {
		if len(family) == 0 {
			continue
		}
		if encoded == "" {
			encoded = patternBytes(name)
		}
		if ignored, matched := ignoreDecision(family, encoded, dir); matched {
			if ignored {
				return false
			}
			whitelist = true
			break
		}
	}
	// Explicit ignore files use the logical path and have the lowest priority.
	if !whitelist && len(o.extraRules) != 0 {
		var ignored bool
		ignored, whitelist = ignoreDecision(o.extraRules, patternBytes(logical), dir)
		if ignored {
			return false
		}
	}
	base := path.Base(name)
	if !dir {
		if include, decided := o.fileType(base); decided {
			return include
		}
	}
	return whitelist || o.hidden || !strings.HasPrefix(base, ".")
}

type grepRule struct {
	pattern string
	include bool
}

type grepFilters struct {
	files []grepRule
	dirs  []string
}

// GNU grep applies file rules in command-line order. Last match wins.
// A leading --include changes the default for unmatched names to excluded.
func (g grepFilters) visible(name string, dir, explicit bool) bool {
	matches := func(glob string) bool {
		if match, _ := path.Match(glob, path.Base(name)); match {
			return true
		}
		if explicit {
			if match, _ := path.Match(glob, name); match {
				return true
			}
		}
		return false
	}
	if dir {
		return !slices.ContainsFunc(g.dirs, matches)
	}
	for _, rule := range slices.Backward(g.files) {
		if matches(rule.pattern) {
			return rule.include
		}
	}
	return len(g.files) == 0 || !g.files[0].include
}
