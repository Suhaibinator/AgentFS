package shell

import (
	_ "embed"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Standard file types from the pinned ripgrep 14.1.1 (Unlicense/MIT).
// Regenerate with rg --type-list > shell/ripgrep-types.txt in the Linux
// reference image. Matching uses only virtual names.
//
//go:embed ripgrep-types.txt
var ripgrepTypes string

// Append to clipped slices only, so extending a built-in type in one
// invocation cannot mutate another invocation's definitions.
var builtinTypes = func() map[string][]string {
	defs := make(map[string][]string)
	for line := range strings.SplitSeq(ripgrepTypes, "\n") {
		if name, globs, ok := strings.Cut(line, ": "); ok {
			defs[name] = slices.Clip(strings.Split(globs, ", "))
		}
	}
	return defs
}()

type typeOption uint8

const (
	typeInclude typeOption = iota
	typeExclude
	typeAdd
	typeClear
)

type typeRule struct {
	value      string
	option     typeOption
	patterns   []*regexp.Regexp
	names      map[string]bool
	extensions map[string]bool
}

type typeDefinitions struct {
	globs       map[string][]string
	bytes       int
	hasIncludes bool
}

func (o *textSearch) addType(name string, include bool) error {
	option := typeExclude
	if include {
		option = typeInclude
	}
	o.types = append(o.types, typeRule{value: name, option: option})
	return nil
}

func (o *textSearch) editType(value string, clear bool) error {
	option := typeAdd
	if clear {
		option = typeClear
	}
	o.types = append(o.types, typeRule{value: value, option: option})
	return nil
}

var errInvalidType = errors.New("invalid definition (format is type:glob, e.g., html:*.html)")
var errTypeLimit = errors.New("file type definitions exceed size limit")

func (d *typeDefinitions) appendGlobs(name string, globs []string) error {
	// Repeated self-includes can double the list per argument. Bound both
	// the slice of string headers and its expanded --type-list output.
	for _, glob := range globs {
		d.bytes += 16 + len(glob)
		if d.bytes > defaultIntermediateBytes {
			return errTypeLimit
		}
	}
	d.globs[name] = append(d.globs[name], globs...)
	return nil
}

func (d *typeDefinitions) add(value string) error {
	name, glob, _ := strings.Cut(value, ":")
	if name == "" || name == "all" || glob == "" {
		return errInvalidType
	}
	for _, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.Is(unicode.Other_Alphabetic, r) {
			return errInvalidType
		}
	}
	op, refs, ok := strings.Cut(glob, ":")
	if !ok {
		return d.appendGlobs(name, []string{glob})
	}
	if op != "include" {
		return errInvalidType
	}
	// All referenced types must already exist. Copy their current globs,
	// so later edits to the source types cannot affect the destination.
	for ref := range strings.SplitSeq(refs, ",") {
		if d.globs[ref] == nil {
			return errInvalidType
		}
	}
	for ref := range strings.SplitSeq(refs, ",") {
		if err := d.appendGlobs(name, d.globs[ref]); err != nil {
			return err
		}
	}
	return nil
}

// rg expands "all" to the names defined at that point in the argument
// list. It resolves every selected name against the final definitions.
func (o *textSearch) resolveTypes() error {
	if len(o.types) == 0 {
		return nil
	}
	d := &typeDefinitions{globs: builtinTypes}
	o.typeDefs = d
	edited := false
	var order []string
	last := make(map[string]int)
	selectType := func(name string, index int) {
		d.hasIncludes = d.hasIncludes || o.types[index].option == typeInclude
		if _, seen := last[name]; !seen {
			order = append(order, name)
		}
		last[name] = index
	}
	for i, rule := range o.types {
		if !edited && (rule.option == typeClear || rule.option == typeAdd) {
			d.globs = maps.Clone(d.globs)
			edited = true
		}
		switch rule.option {
		case typeClear:
			delete(d.globs, rule.value)
		case typeAdd:
			if err := d.add(rule.value); err != nil {
				return err
			}
		default:
			if rule.value == "all" {
				for name := range d.globs {
					selectType(name, i)
				}
			} else {
				selectType(rule.value, i)
			}
		}
	}

	// Validate selectors in argument order. Only the last selector for
	// each complex glob needs a matcher. Even a shadowed positive selector
	// still excludes unmatched files through hasIncludes.
	type matcher struct {
		pattern *regexp.Regexp
		index   int
	}
	matchers := make(map[string]matcher)
	for _, name := range order {
		globs := d.globs[name]
		if globs == nil {
			return fmt.Errorf("unrecognized file type: %s", name)
		}
		index := last[name]
		for _, glob := range globs {
			if o.types[index].addSimpleGlob(glob) {
				continue
			}
			m, ok := matchers[glob]
			if !ok {
				re, err := compileTypeGlob(glob)
				if err != nil {
					return fmt.Errorf("error parsing glob '%s': %w", glob, err)
				}
				m.pattern = re
			}
			m.index = max(m.index, index)
			matchers[glob] = m
		}
	}
	for _, m := range matchers {
		rule := &o.types[m.index]
		rule.patterns = append(rule.patterns, m.pattern)
	}
	o.types = slices.DeleteFunc(o.types, func(r typeRule) bool {
		return len(r.patterns) == 0 && len(r.names) == 0 && len(r.extensions) == 0
	})
	return nil
}

// Most built-in types are simple filename or extension tests. Use the
// original basename bytes directly and reserve regexes for complex globs.
func (r *typeRule) addSimpleGlob(glob string) bool {
	const meta = "*?[]{}\\"
	if strings.HasPrefix(glob, "*.") && !strings.ContainsAny(glob[2:], "."+meta) {
		if r.extensions == nil {
			r.extensions = make(map[string]bool)
		}
		r.extensions[glob[1:]] = true
		return true
	}
	if !strings.ContainsAny(glob, meta) {
		if r.names == nil {
			r.names = make(map[string]bool)
		}
		r.names[glob] = true
		return true
	}
	return false
}

func compileTypeGlob(glob string) (*regexp.Regexp, error) {
	if (len(glob)-len(strings.TrimRight(glob, "\\")))%2 != 0 {
		return nil, errors.New("dangling '\\'")
	}
	// The input is a basename. A leading '*' can consume its entire
	// prefix, so let the regex engine search directly for the suffix.
	prefix := "(?s)^"
	if strings.HasPrefix(glob, "*.") {
		prefix = "(?s)"
		glob = glob[1:]
	}
	expr, err := ignoreGlob(glob, posixDialect{})
	if err != nil {
		return nil, err
	}
	// Validate range endpoints as characters before matching bytes.
	encoded, _ := regexpByteInput(expr, false)
	return regexp.Compile(prefix + encoded + "$")
}

func (o *textSearch) fileType(base string) (include, matched bool) {
	if o.typeDefs == nil {
		return false, false
	}
	var encoded string
	extension := path.Ext(base)
	for _, rule := range slices.Backward(o.types) {
		if rule.names[base] || rule.extensions[extension] {
			return rule.option == typeInclude, true
		}
		if len(rule.patterns) > 0 && encoded == "" {
			encoded, _ = regexpByteInput(base, false)
		}
		for _, pattern := range rule.patterns {
			if pattern.MatchString(encoded) {
				return rule.option == typeInclude, true
			}
		}
	}
	return false, o.typeDefs.hasIncludes
}

func (o *textSearch) typeListing() string {
	if o.typeDefs == nil {
		return ripgrepTypes
	}
	var out strings.Builder
	defs := o.typeDefs.globs
	for _, name := range slices.Sorted(maps.Keys(defs)) {
		globs := slices.Clone(defs[name])
		slices.Sort(globs)
		out.WriteString(name)
		out.WriteString(": ")
		out.WriteString(strings.Join(globs, ", "))
		out.WriteByte('\n')
	}
	return out.String()
}
