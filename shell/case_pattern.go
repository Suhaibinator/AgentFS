package shell

import (
	"context"
	"fmt"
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
	if !e.utf8Locale() {
		pattern, _ = regexpByteInput(pattern, false)
		subject, _ = regexpByteInput(subject, false)
	}
	matcher := compileCasePattern(pattern)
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

func compileCasePattern(pattern string) *regexp.Regexp {
	pattern = shellPattern(pattern)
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
				if end := caseClassEnd(pattern, i+1); end >= 0 {
					appendCaseClass(&re, pattern[i:end+1])
					i = end + 1
					continue
				}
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

func caseClassEnd(pattern string, start int) int {
	for i := start; i < len(pattern); i++ {
		switch pattern[i] {
		case ']':
			return i
		case '\\':
			i++
		}
	}
	return -1
}

func appendCaseClass(re *strings.Builder, class string) {
	for i := 0; i < len(class); i++ {
		if class[i] == '\\' {
			r, width := utf8.DecodeRuneInString(class[i+1:])
			fmt.Fprintf(re, `\x{%X}`, r)
			i += width
			continue
		}
		re.WriteByte(class[i])
	}
}
