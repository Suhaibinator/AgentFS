package shell

import (
	_ "embed"
	"errors"
	"fmt"
	"maps"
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

type typeOption uint8

const (
	typeInclude typeOption = iota
	typeExclude
	typeAdd
	typeClear
)

type typeRule struct {
	value    string
	option   typeOption
	patterns []*regexp.Regexp
}

type typeDefinitions struct {
	globs map[string][]string
	bytes int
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
	d := &typeDefinitions{globs: make(map[string][]string)}
	o.typeDefs = d
	for line := range strings.SplitSeq(ripgrepTypes, "\n") {
		if name, globs, ok := strings.Cut(line, ": "); ok {
			d.globs[name] = strings.Split(globs, ", ")
		}
	}
	var order []string
	last := make(map[string]int)
	selectType := func(name string, index int) {
		if _, seen := last[name]; !seen {
			order = append(order, name)
		}
		last[name] = index
	}
	for i, rule := range o.types {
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

	// Validate selectors in argument order. Only the last selector for a
	// glob can decide a match. Keep earlier positive rules for the default
	// exclusion of unmatched files, without duplicating matcher work.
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
	return nil
}

func compileTypeGlob(glob string) (*regexp.Regexp, error) {
	if (len(glob)-len(strings.TrimRight(glob, "\\")))%2 != 0 {
		return nil, errors.New("dangling '\\'")
	}
	// ripgrep's globset matches bytes, including for '?' in UTF-8 names.
	encoded, _ := regexpByteInput(glob, false)
	expr, err := overrideGlob(encoded)
	if err != nil {
		return nil, err
	}
	return regexp.Compile("(?s)^" + expr + "$")
}

func (o *textSearch) fileType(base string) (include, matched bool) {
	if len(o.types) == 0 {
		return false, false
	}
	base, _ = regexpByteInput(base, false)
	for _, rule := range slices.Backward(o.types) {
		for _, pattern := range rule.patterns {
			if pattern.MatchString(base) {
				return rule.option == typeInclude, true
			}
		}
		matched = matched || rule.option == typeInclude
	}
	return false, matched
}

func (o *textSearch) typeListing() string {
	if o.typeDefs == nil {
		return ripgrepTypes
	}
	var out strings.Builder
	defs := o.typeDefs.globs
	for _, name := range slices.Sorted(maps.Keys(defs)) {
		slices.Sort(defs[name])
		out.WriteString(name)
		out.WriteString(": ")
		out.WriteString(strings.Join(defs[name], ", "))
		out.WriteByte('\n')
	}
	return out.String()
}
