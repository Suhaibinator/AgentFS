package shell

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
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
	pattern = strings.TrimPrefix(pattern, "/")
	encoded := patternBytes(pattern)
	if len(encoded) != len(pattern) && strings.Contains(pattern, "[") {
		if _, err := overrideGlob(pattern); err != nil {
			return "", err
		}
	}
	return overrideGlob(encoded)
}

// Translate brace alternatives in a single expression. Expanding a product
// of alternating groups into separate patterns would cost exponential space.
func overrideGlob(glob string) (string, error) {
	var expr strings.Builder
	start, depth := 0, 0
	for i := 0; i < len(glob); i++ {
		switch glob[i] {
		case '\\':
			i++
			continue
		case '[':
			end, ok := posixBracketEnd(glob, i)
			if !ok {
				return "", fmt.Errorf("unclosed character class; missing ']'")
			}
			i = end - 1
			continue
		case '{', '}':
		case ',':
			if depth == 0 {
				continue
			}
		default:
			continue
		}
		part, err := ignoreGlob(glob[start:i], posixDialect{})
		if err != nil {
			return "", err
		}
		expr.WriteString(part)
		switch glob[i] {
		case '{':
			depth++
			expr.WriteString("(?:")
		case '}':
			if depth == 0 {
				return "", fmt.Errorf("unopened alternate group; missing '{' (maybe escape '}' with '[}]'?)")
			}
			depth--
			expr.WriteByte(')')
		case ',':
			expr.WriteByte('|')
		}
		start = i + 1
	}
	if depth > 0 {
		return "", fmt.Errorf("unclosed alternate group; missing '}' (maybe escape '{' with '[{]'?)")
	}
	part, err := ignoreGlob(glob[start:], posixDialect{})
	if err != nil {
		return "", err
	}
	expr.WriteString(part)
	return expr.String(), nil
}

// Glob overrides take priority over ignore files. A type can whitelist a
// dotfile, but cannot restore a file excluded by an ignore rule.
func (o *textSearch) visible(cwd, name string, dir bool, families [][]ignoreRule) bool {
	if len(o.globs.rules) != 0 {
		relative := strings.TrimPrefix(name, strings.TrimSuffix(cwd, "/")+"/")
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
