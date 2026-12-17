package shell

import (
	"context"
	"errors"
	"iter"
	"strconv"
	"strings"
)

// Ripgrep replacement references are greedy ($1x is the name 1x). Braces
// delimit a name, $$ inserts a dollar and unknown groups expand to empty.
type replacementPart struct {
	literal string
	group   int // twice the internal capture number, or -1 for a literal
}

func (m *lineRegexp) replacement(template string) []replacementPart {
	var parts []replacementPart
	literal := func(text string) {
		if text != "" {
			parts = append(parts, replacementPart{text, -1})
		}
	}
	noClosingBrace := false
	for template != "" {
		prefix, rest, found := strings.Cut(template, "$")
		literal(prefix)
		if !found {
			break
		}
		template = rest
		if strings.HasPrefix(template, "$") {
			literal("$")
			template = template[1:]
			continue
		}
		var name string
		if !noClosingBrace && strings.HasPrefix(template, "{") {
			var ok bool
			name, rest, ok = strings.Cut(template[1:], "}")
			if !ok {
				noClosingBrace = true
				literal("$")
				continue
			}
		} else {
			n := 0
			for n < len(template) && asciiWordRune(rune(template[n])) {
				n++
			}
			if n == 0 {
				literal("$")
				continue
			}
			name, rest = template[:n], template[n:]
		}
		template = rest
		group := -1
		if n, err := strconv.ParseUint(name, 10, 32); err == nil {
			if n < uint64(len(m.groups)) {
				group = m.groups[n]
			}
		} else if name != "" {
			group = m.re.SubexpIndex(name)
		}
		if group >= 0 {
			parts = append(parts, replacementPart{group: 2 * group})
		}
	}
	return parts
}

var errReplacementLimit = errors.New("replacement exceeds output limit")

// Positions for --column, --vimgrep and -o refer to the replaced text.
// Bound both the expanded text and the position table independently of
// how much a capture is repeated. Nothing is written to the filesystem.
func (o *textSearch) replaceMatches(ctx context.Context, m *lineRegexp, text string, all, includeEnd bool) (string, iter.Seq2[int, int], error) {
	var out strings.Builder
	var spans [][2]int
	appendText := func(s string) bool {
		if len(s) > defaultIntermediateBytes-out.Len() {
			return false
		}
		out.WriteString(s)
		return true
	}
	prev := 0
	for match := range m.matchIndices(ctx, text, true, includeEnd) {
		if !appendText(text[prev:match[0]]) {
			return "", nil, errReplacementLimit
		}
		start := out.Len()
		for _, part := range o.replacement {
			piece := part.literal
			if g := part.group; g >= 0 {
				if match[g] < 0 {
					continue
				}
				piece = text[match[g]:match[g+1]]
			}
			if !appendText(piece) {
				return "", nil, errReplacementLimit
			}
		}
		if len(spans) == 0 || all {
			if len(spans) >= defaultIntermediateBytes/16 {
				return "", nil, errReplacementLimit
			}
			spans = append(spans, [2]int{start, out.Len()})
		}
		prev = match[1]
	}
	if !appendText(text[prev:]) {
		return "", nil, errReplacementLimit
	}
	return out.String(), func(yield func(int, int) bool) {
		for _, span := range spans {
			if ctx.Err() != nil || !yield(span[0], span[1]) {
				return
			}
		}
	}, ctx.Err()
}
