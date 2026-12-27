package shell

import (
	"context"
	"regexp"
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

func compileShellPattern(pattern string, utf8Locale bool) *regexp.Regexp {
	matcher, _ := compileGlobPattern(pattern, posixDialect{unicodeClasses: utf8Locale})
	return matcher
}

// Both Bash and find match entire strings. C-locale callers map each byte
// to one rune with patternBytes before compiling and matching.
func compileGlobPattern(pattern string, dialect posixDialect) (*regexp.Regexp, error) {
	dialect.shellGlob = true
	dialect.shellBracketEscapes = true
	var re strings.Builder
	re.WriteString(`(?s)\A`)
	nextBracket := 0
	for i := 0; i < len(pattern); {
		switch pattern[i] {
		case '*':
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
	return regexp.Compile(re.String())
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
