package shell

import (
	"errors"
	"fmt"
	"regexp"
	"regexp/syntax"
	"strconv"
	"strings"
	"sync"
)

var ripgrepPatternTooLarge = fmt.Errorf("search patterns exceed %d bytes after translation. Run smaller searches separately", maxExpansionBytes)

func ripgrepPattern(patterns []string, fixed bool) (string, error) {
	remaining := maxExpansionBytes
	alternatives := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		remaining -= len("(?:)|")
		if len(pattern) > remaining {
			return "", ripgrepPatternTooLarge
		}
		if fixed {
			pattern = regexp.QuoteMeta(pattern)
		} else {
			var err error
			pattern, err = ripgrepEscapes(pattern, remaining)
			if err != nil {
				return "", err
			}
		}
		remaining -= len(pattern)
		if remaining < 0 {
			return "", ripgrepPatternTooLarge
		}
		alternatives = append(alternatives, "(?:"+pattern+")")
	}
	pattern := strings.Join(alternatives, "|")
	parsed, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return "", fmt.Errorf("%w. Use -F to search for literal text", err)
	}
	if containsNewlineLiteral(parsed) {
		return "", unsupportedRipgrepMultiline
	}
	return pattern, nil
}

// Parsing combines compatible literal alternatives into character classes.
// A class containing other characters can still match within an input line.
func containsNewlineLiteral(expression *syntax.Regexp) bool {
	if expression.Op == syntax.OpRepeat && expression.Max == 0 {
		return false
	}
	if expression.Op == syntax.OpLiteral {
		for _, r := range expression.Rune {
			if r == '\n' {
				return true
			}
		}
	}
	for _, child := range expression.Sub {
		if containsNewlineLiteral(child) {
			return true
		}
	}
	return false
}

const (
	ripgrepWordClass  = `\pL\pM\p{Nl}\p{Nd}\p{Pc}\x{200C}\x{200D}`
	ripgrepDigitClass = `\p{Nd}`
	ripgrepSpaceClass = `\pZ\x{0009}-\x{000D}\x{0085}`
)

// Expand Unicode character classes, including their complements in brackets.
func ripgrepShorthand(escape byte, inClass bool) (string, bool) {
	var members string
	switch escape | 0x20 {
	case 'w':
		members = ripgrepWordClass
	case 'd':
		members = ripgrepDigitClass
	case 's':
		members = ripgrepSpaceClass
	default:
		return "", false
	}
	if escape >= 'a' {
		if inClass {
			return members, true
		}
		return "[" + members + "]", true
	}
	negated := "[^" + members + "]"
	if !inClass {
		return negated, true
	}
	return ripgrepComplements[escape](), true
}

var ripgrepComplements = map[byte]func() string{
	'W': sync.OnceValue(func() string { return ripgrepComplement(ripgrepWordClass) }),
	'D': sync.OnceValue(func() string { return ripgrepComplement(ripgrepDigitClass) }),
	'S': sync.OnceValue(func() string { return ripgrepComplement(ripgrepSpaceClass) }),
}

// Go character classes cannot nest. Spell the complement as ranges.
func ripgrepComplement(members string) string {
	expression, _ := syntax.Parse("[^"+members+"]", syntax.Perl)
	var ranges strings.Builder
	for i := 0; i < len(expression.Rune); i += 2 {
		fmt.Fprintf(&ranges, "\\x{%X}", expression.Rune[i])
		if end := expression.Rune[i+1]; end != expression.Rune[i] {
			fmt.Fprintf(&ranges, "-\\x{%X}", end)
		}
	}
	return ranges.String()
}

// Validate escape syntax and translate Unicode escapes into Go spellings.
func ripgrepEscapes(pattern string, limit int) (string, error) {
	var converted strings.Builder
	start := 0
	replace := func(begin, end int, value string) error {
		if converted.Len()+begin-start+len(value) > limit {
			return ripgrepPatternTooLarge
		}
		converted.WriteString(pattern[start:begin])
		converted.WriteString(value)
		start = end
		return nil
	}
	inClass, firstMember := false, 0
	for i := 0; i < len(pattern); i++ {
		if pattern[i] == '[' {
			if !inClass {
				inClass, firstMember = true, i+1
				if firstMember < len(pattern) && pattern[firstMember] == '^' {
					firstMember++
				}
				continue
			}
			if strings.HasPrefix(pattern[i:], "[:") {
				if close := strings.Index(pattern[i+2:], ":]"); close >= 0 {
					i += close + 3
					continue
				}
			}
			return "", errors.New("nested regex character classes are unsupported. Use a single class with explicit characters or ranges")
		}
		if inClass && pattern[i] == ']' && i != firstMember {
			inClass = false
		}
		if inClass && i+1 < len(pattern) && pattern[i] == pattern[i+1] && strings.ContainsRune("&~-", rune(pattern[i])) {
			return "", errors.New("regex character class set operations are unsupported. Use a class with explicit characters or ranges")
		}
		if pattern[i] != '\\' || i+1 == len(pattern) {
			continue
		}
		i++
		escape := pattern[i]
		switch {
		case escape >= '0' && escape <= '9':
			return "", errors.New("regex backreferences and octal escapes are unsupported. Use -F to match the escape literally, or use \\x{...} for a character value")
		case escape == 'Q' || escape == 'E':
			return "", errors.New("regex quoting escapes are unsupported. Use -F to search for literal text")
		case escape == 'b' || escape == 'B':
			return "", errors.New("Unicode word boundary assertions are unsupported. Use rg -w PATTERN for whole-word matching")
		}
		if replacement, ok := ripgrepShorthand(escape, inClass); ok {
			if err := replace(i-1, i+1, replacement); err != nil {
				return "", err
			}
			continue
		}
		if escape != 'u' && escape != 'U' {
			continue
		}
		end := i + 5
		if escape == 'U' {
			end = i + 9
		}
		digitsStart, digitsEnd := i+1, end
		if i+1 < len(pattern) && pattern[i+1] == '{' {
			close := strings.IndexByte(pattern[i+2:], '}')
			if close < 0 {
				return "", errors.New("unterminated Unicode regex escape. Use -F for literal text")
			}
			digitsStart, digitsEnd = i+2, i+2+close
			end = digitsEnd + 1
		}
		if end > len(pattern) {
			return "", errors.New("incomplete Unicode regex escape. Use \\x{...} for a character value or -F for literal text")
		}
		digits := pattern[digitsStart:digitsEnd]
		value, err := strconv.ParseUint(digits, 16, 32)
		if err != nil {
			return "", errors.New("invalid Unicode regex escape. Use \\x{...} for a character value or -F for literal text")
		}
		if err := replace(i-1, end, fmt.Sprintf("\\x{%X}", value)); err != nil {
			return "", err
		}
		i = end - 1
	}
	if start == 0 {
		return pattern, nil
	}
	if converted.Len()+len(pattern)-start > limit {
		return "", ripgrepPatternTooLarge
	}
	converted.WriteString(pattern[start:])
	return converted.String(), nil
}
