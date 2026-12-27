package shell

import (
	"context"
	"regexp"
	"strings"
	"unicode/utf8"
)

// caseMatch matches a shell pattern against a string. Unlike filename
// expansion, wildcards can match slash and leading dot.
func (e *expansion) caseMatch(ctx context.Context, w word, subject string) (bool, error) {
	fields, err := e.expandFields(ctx, w, false, true)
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
	// C-locale callers already map each byte to a rune with patternBytes.
	dialect := posixDialect{shellGlob: true, shellBracketEscapes: true, unicodeClasses: utf8Locale}
	var re strings.Builder
	re.WriteString(`(?s)\A`)
	bracketsPossible := true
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
			if bracketsPossible {
				class, next, err := posixBracketDialect(pattern, i, dialect)
				if err == nil {
					re.WriteString(class)
					i = next
					continue
				}
				if err != errUnmatchedBracket {
					return nil
				}
				// An unclosed [ is literal. Avoid rescanning the entire
				// suffix for each [ while still honoring later wildcards.
				bracketsPossible = false
			}
		case '\\':
			i++
			if i == len(pattern) {
				return nil
			}
		}
		_, width := utf8.DecodeRuneInString(pattern[i:])
		re.WriteString(regexp.QuoteMeta(pattern[i : i+width]))
		i += width
	}
	re.WriteString(`\z`)
	matcher, _ := regexp.Compile(re.String())
	return matcher
}

// Bash accepts word and ascii in addition to the POSIX class names.
// In C.UTF-8 non-breaking spaces are graphical punctuation, while ordinary
// space separators are printable but not graphical.
func shellGlobClass(name string, utf8Locale bool) string {
	if utf8Locale {
		const symbols = `\p{M}\p{P}\p{S}\p{Cf}\p{Co}\p{No}`
		const nonBreaking = `\x{A0}\x{2007}\x{202F}`
		switch name {
		case "word":
			return unicodePOSIXClasses["alnum"] + "_"
		case "cntrl":
			return `\p{Cc}\p{Zl}\p{Zp}`
		case "print":
			return `\p{L}\p{N}\p{Zs}` + symbols
		case "graph":
			return `\p{L}\p{N}` + symbols + nonBreaking
		case "punct":
			return symbols + nonBreaking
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
