package shell

import (
	"context"
	"regexp"
	"regexp/syntax"
	"strings"
	"unicode"
	"unicode/utf8"
)

// caseMatch matches a shell pattern against a string. Unlike filename
// expansion, wildcards can match slash and leading dot.
func (e *expansion) caseMatch(ctx context.Context, w word, subject string) (bool, error) {
	fields, err := e.expandFields(ctx, w, patternField)
	if err != nil {
		return false, err
	}
	pattern := fields[0].pattern
	if !strings.ContainsAny(pattern, `\*?[`) {
		return pattern == subject, nil
	}
	utf8Locale := e.utf8Locale()
	if !utf8Locale {
		pattern = patternBytes(pattern)
		subject = patternBytes(subject)
	}
	matcher := compileShellPattern(pattern, utf8Locale)
	if matcher == nil {
		return false, ctx.Err()
	}
	matched := matcher.MatchReader(caseSubject{ctx, strings.NewReader(subject)})
	return matched, ctx.Err()
}

type caseSubject struct {
	ctx   context.Context
	input *strings.Reader
}

func (s caseSubject) ReadRune() (rune, int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, 0, err
	}
	return s.input.ReadRune()
}

// Most globs can use a plain boolean match. Bash commits to a match
// between two stars even if the rest of the pattern fails. A nested
// bracket can give that match two endings. For that case only, a
// capture marks the path on which Bash stops without a full match.
type shellPattern struct{ *regexp.Regexp }

func (p *shellPattern) MatchString(s string) bool {
	if p.NumSubexp() == 0 {
		return p.Regexp.MatchString(s)
	}
	found := p.FindStringSubmatchIndex(s)
	return found != nil && found[2] < 0
}

func (p *shellPattern) MatchReader(s caseSubject) bool {
	if p.NumSubexp() == 0 {
		return p.Regexp.MatchReader(s)
	}
	found := p.FindReaderSubmatchIndex(s)
	return found != nil && found[2] < 0
}

func compileShellPattern(pattern string, utf8Locale bool) *shellPattern {
	matcher, _ := compileGlobPattern(pattern, posixDialect{unicodeClasses: utf8Locale})
	if matcher == nil {
		return nil
	}
	return &shellPattern{matcher}
}

// Both Bash and find match entire strings. C-locale callers map each byte
// to one rune with patternBytes before compiling and matching.
func compileGlobPattern(pattern string, dialect posixDialect) (*regexp.Regexp, error) {
	dialect.shellGlob = true
	dialect.shellBracketEscapes = true
	var re strings.Builder
	re.WriteString(`(?s)\A`)
	nextBracket := 0
	choice := -1
	stop := ""
	var early string
	for i := 0; i < len(pattern); {
		switch pattern[i] {
		case '*':
			if !dialect.fnmatch && choice < 0 {
				dialect.globChoice = &early
			} else if choice >= 0 && stop == "" {
				stop = re.String()[choice:]
			}
			re.WriteString(".*")
			i++
			for i < len(pattern) && pattern[i] == '*' {
				i++
			}
			continue
		case '?':
			re.WriteByte('.')
			i++
			continue
		case '[':
			if i >= nextBracket {
				class, next, err := posixBracketDialect(pattern, i, dialect)
				if err == nil {
					if early != "" {
						choice = re.Len()
						if prefix, _, ok := strings.Cut(early, ".*"); ok {
							stop = prefix
						}
						dialect.globChoice, early = nil, ""
					}
					re.WriteString(class)
					i = next
					continue
				}
				if err != errUnmatchedBracket {
					return nil, err
				}
				// An unclosed [ is literal. A nested class can still
				// form a bracket of its own, as in [[=a=]. Otherwise
				// avoid rescanning the suffix for each subsequent [.
				nextBracket = next
				if nextBracket == 0 {
					nextBracket = len(pattern)
				}
			}
		case '\\':
			i++
			if i == len(pattern) {
				return nil, errRegexTrailingBackslash
			}
		}
		r, width := utf8.DecodeRuneInString(pattern[i:])
		if dialect.fnmatch && dialect.ignoreCase {
			r = unicode.ToLower(r)
			re.WriteByte('[')
			writeFindFoldedRange(&re, r, r)
			re.WriteByte(']')
		} else {
			re.WriteString(regexp.QuoteMeta(pattern[i : i+width]))
		}
		i += width
	}
	re.WriteString(`\z`)
	if stop != "" {
		// Try each position of the preceding star in order. Prefer the
		// complete match, then stop if we already reached the next star.
		// The regular expression stays linear in the size of the glob.
		full := re.String()
		return regexp.Compile("(?U)" + full[:choice] + "(?:" + full[choice:] + "|(" + stop + "))")
	}
	return regexp.Compile(re.String())
}

// A successful bracket match skips later members. Bash and fnmatch
// can resume at a different ']' on this path than when reading members.
// Keep both endings when a nested bracket makes that distinction visible.
type bracketMatch struct {
	offset   int    // expression length before the nested member
	resume   int    // next pattern byte after a match, -1 for no match
	exclude  int    // expression length through rejected members
	first    string // matches through an equivalence member containing a bracket
	trailing string // suffix containing a bracket on the early path
}

func (m *bracketMatch) nested(p string, i, offset int, rangeEnd, fnmatch bool) {
	if offset <= 1 {
		return
	}
	kind := p[i+1]
	value, n := utf8.DecodeRuneInString(p[i+2:])
	end := i + 2 + n
	switch {
	case m.offset != 0:
		// A range can expose a malformed [= inside a valid [=x=].
		// fnmatch rejects intervening matches that skip that opener.
		if fnmatch && i < m.resume && kind == '=' && !strings.HasPrefix(p[end:], "=]") {
			m.exclude = offset
		}
	case kind == '=' && fnmatch:
		// fnmatch validates even a skipped equivalence member.
		if !strings.HasPrefix(p[end:], "=]") {
			m.offset, m.resume = offset, -1
		} else if rangeEnd {
			m.offset, m.resume = offset, end+2
		}
	case !fnmatch && !rangeEnd && kind == '=' && strings.HasPrefix(p[end:], "=]") && (value == '[' || value == ']'):
		// A literal bracket is a delimiter during the skip scan.
		m.offset, m.resume = offset, end
		if value == '[' {
			m.resume += 2
		}
	case !fnmatch && kind == '.' && value == '[' && strings.HasPrefix(p[end:], ".]"):
		// A nested collating opener needs an additional closing bracket.
		rest := p[end+2:]
		if k := strings.IndexAny(rest, "[]"); k < 0 || rest[k] == ']' {
			m.offset, m.resume = offset, -1
		}
	case rangeEnd && kind == ':' || kind == '=' && (rangeEnd || !strings.HasPrefix(p[end:], "=]")):
		// Normal parsing treats the opener literally. The skip scan
		// steps past the paired delimiters and seeks the outer ']'.
		close := strings.IndexAny(p[i+2:], "[]")
		if close > 0 && p[i+close+1] == kind && p[i+close+2] == ']' {
			m.offset, m.resume = offset, i+close+3
		}
	}
}

// A literal bracket inside [=x=] can give an earlier member its own
// ending. Preserve that choice when a failed [=x=] also reads past ']'.
func (m *bracketMatch) continueAfterEquivalence(p string, i int, class string, dialect posixDialect) bool {
	previous := *m
	// [=[=] resumes at the outer ']', while [=]=] leaves "=]" before it.
	if previous.offset != 0 && previous.resume != i && previous.resume != i-2 {
		return false
	}
	if !m.scanBracketSuffix(p[i+1:], dialect) {
		return false
	}
	if previous.offset != 0 {
		m.first, _ = previous.pattern(p, class+"]", i+1, nil)
	}
	m.offset, m.resume = len(class), i+1
	return true
}

// Bash continues past a failed equivalence test up to the next closing
// bracket. A plain bracket in that span remains a pattern on the early path.
func (m *bracketMatch) scanBracketSuffix(rest string, dialect posixDialect) bool {
	i := strings.IndexAny(rest, "[]\\")
	if i < 0 || rest[i] == '\\' {
		return false
	}
	if rest[i] == ']' {
		return true
	}
	// Leave ranges starting at ']' and overlapping POSIX delimiters
	// to the normal parser. Only split at a self-contained bracket.
	body := rest[i+1:]
	end := strings.IndexAny(body, "[]\\:=.")
	if rest[0] == '-' || end <= 0 || body[end] != ']' {
		return false
	}
	// Limiting the input to a single plain bracket prevents nested parsing.
	part, _, err := posixBracketDialect(rest[:i+end+2], i, dialect)
	if err != nil {
		return false
	}
	m.trailing = bracketSuffix(rest[:i]) + part
	return true
}

func (m bracketMatch) pattern(p string, class string, next int, choice *string) (string, int) {
	if m.resume >= next {
		// Member parsing stopped inside the skipped member. For [=]=]
		// it can even stop at the literal ']'. Look for the outer ']'
		// only after the complete member.
		k := strings.IndexAny(p[m.resume:], "[]")
		if k < 0 || p[m.resume+k] != ']' {
			return class, next
		}
		m.resume += k + 1
	}
	early := class[:m.offset] + "]"
	excluded := early
	if m.exclude > m.offset {
		excluded = class[:m.exclude] + "]"
	}
	late := bracketDifference(class, excluded)
	if m.resume < 0 {
		return late, next
	}
	if m.first != "" {
		early = m.first
	}
	if m.trailing != "" {
		if choice != nil {
			*choice = early + m.trailing
		}
		return "(?:" + early + m.trailing + "|" + late + ")", next
	}
	end := max(next, m.resume)
	if strings.ContainsAny(p[min(next, m.resume):end], "[\\") {
		return class, next
	}
	return "(?:" + early + bracketSuffix(p[m.resume:end]) + "|" + late + bracketSuffix(p[next:end]) + ")", end
}

func bracketSuffix(pattern string) string {
	text := regexp.QuoteMeta(pattern)
	text = strings.ReplaceAll(text, `\*`, ".*")
	return strings.ReplaceAll(text, `\?`, ".")
}

// A character that already matched cannot backtrack into a second
// interpretation if its suffix fails. Subtract early from all by negating
// the union of early and the complement of all.
func bracketDifference(all, early string) string {
	outside, err := syntax.Parse("[^"+all[1:], syntax.Perl)
	if err != nil {
		return `[^\s\S]`
	}
	switch outside.Op {
	case syntax.OpCharClass:
		ranges := bracketWithout(outside.Rune, false)
		return "[^" + early[1:len(early)-1] + ranges[1:]
	case syntax.OpLiteral:
		return "[^" + early[1:len(early)-1] + regexp.QuoteMeta(string(outside.Rune)) + "]"
	default:
		return `[^\s\S]`
	}
}

// Bash accepts word and ascii in addition to the POSIX class names.
func shellGlobClass(name string, utf8Locale bool) string {
	if utf8Locale {
		if name == "word" {
			return unicodePOSIXClasses["alnum"] + "_"
		}
		if members, ok := unicodePOSIXClasses[name]; ok {
			return members
		}
	}
	if posixClassNames[name] || name == "word" || name == "ascii" {
		return "[:" + name + ":]"
	}
	return ""
}
