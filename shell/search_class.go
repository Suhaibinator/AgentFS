package shell

import (
	"regexp/syntax"
	"strings"
	"unicode"
)

// A class is a sorted list of inclusive rune intervals, in regexp/syntax
// format. Combine two lists at the points where membership changes. This
// also handles complements without enumerating all Unicode code points.
type runeClass []rune

func combineClasses(a, b runeClass, op byte) runeClass {
	var out runeClass
	inside := false
	edge := func(c runeClass, i int) rune {
		if i == len(c) {
			return unicode.MaxRune + 2
		}
		return c[i] + rune(i%2)
	}
	for i, j := 0, 0; i < len(a) || j < len(b); {
		x, y := edge(a, i), edge(b, j)
		if x <= y {
			i++
		}
		if y <= x {
			j++
		}
		left, right := i%2 != 0, j%2 != 0
		next := left || right
		switch op {
		case '&':
			next = left && right
		case '-':
			next = left && !right
		case '~':
			next = left != right
		}
		if inside != next {
			point := min(x, y)
			if inside {
				point--
			}
			out = append(out, point)
			inside = next
		}
	}
	return out
}

// Find the next nested class, set operator or closing bracket. Leave
// escapes, leading literal ']' and POSIX classes to the simple translator.
func classDelimiter(s string, i int, first bool) int {
	if first {
		if i < len(s) && s[i] == ']' {
			i++
		} else {
			for i < len(s) && s[i] == '-' {
				i++
			}
		}
	}
	for ; i < len(s); i++ {
		switch s[i] {
		case '\\':
			if i+1 < len(s) {
				i++
			}
		case ']':
			return i
		case '[':
			if strings.HasPrefix(s[i:], "[:") {
				if n := strings.Index(s[i+2:], ":]"); n >= 0 {
					i += n + 3
					continue
				}
			}
			return i
		case '&', '-', '~':
			if i+1 < len(s) && s[i+1] == s[i] {
				return i
			}
		}
	}
	return i
}

type classParser struct {
	pattern string
	fold    bool
	raw     bool
	budget  int
}

// The simple translator expands shorthands such as \w inside ordinary
// bracket expressions. Fold before subtraction or intersection, since
// applying -i only after the set operations would restore excluded runes.
func (p *classParser) simple(raw string) (runeClass, error) {
	if strings.HasPrefix(raw, "^") {
		raw = "\\" + raw
	}
	expr, err := ripgrepEscapes("["+raw+"]", p.budget, p.fold, p.raw)
	if err != nil {
		return nil, err
	}
	p.budget -= len(expr)
	flags := syntax.Perl
	if p.fold {
		flags |= syntax.FoldCase
	}
	re, err := syntax.Parse(expr, flags)
	if err != nil {
		return nil, err
	}
	switch re.Op {
	case syntax.OpLiteral:
		r := re.Rune[0]
		set := runeClass{r, r}
		if re.Flags&syntax.FoldCase != 0 {
			for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
				set = combineClasses(set, runeClass{f, f}, '|')
			}
		}
		return set, nil
	case syntax.OpAnyChar:
		return runeClass{0, unicode.MaxRune}, nil
	case syntax.OpAnyCharNotNL:
		return runeClass{0, '\n' - 1, '\n' + 1, unicode.MaxRune}, nil
	}
	return re.Rune, nil
}

// Adjacent items form a union. &&, -- and ~~ have equal precedence and
// associate to the left. Bound both recursion and work on intermediate sets.
func (p *classParser) parse(start, depth int) (runeClass, int, error) {
	if depth > 250 {
		return nil, 0, ripgrepPatternTooLarge
	}
	s := p.pattern
	i := start + 1
	negate := i < len(s) && s[i] == '^'
	if negate {
		i++
	}
	var left, right runeClass
	op := byte('|')
	first := true
	for {
		end := classDelimiter(s, i, first)
		first = false
		if end == len(s) {
			return nil, 0, regexProblem{start, 1, "unclosed character class"}
		}
		if end > i {
			set, err := p.simple(s[i:end])
			if err != nil {
				return nil, 0, err
			}
			right = combineClasses(right, set, '|')
		}
		if s[end] == '[' {
			nested, next, err := p.parse(end, depth+1)
			if err != nil {
				return nil, 0, err
			}
			right = combineClasses(right, nested, '|')
			i = next
		} else {
			left = combineClasses(left, right, op)
			if s[end] == ']' {
				if negate {
					left = combineClasses(runeClass{0, unicode.MaxRune}, left, '-')
				}
				return left, end + 1, nil
			}
			right, op, i = nil, s[end], end+2
		}
		p.budget -= len(left) + len(right) + 1
		if p.budget < 0 {
			return nil, 0, ripgrepPatternTooLarge
		}
	}
}

// Track scoped and unscoped inline i flags. Go handles the flags in the
// final expression, but class algebra must know the setting before then.
func classFold(fold bool, group string) bool {
	if !strings.HasPrefix(group, "(?") {
		return fold
	}
	enable := true
	for _, flag := range group[2:] {
		switch flag {
		case 'i':
			fold = enable
		case '-':
			enable = false
		case 'm', 's', 'U':
		default:
			return fold
		}
	}
	return fold
}
