package shell

import (
	"errors"
	"fmt"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"sync"
)

var ripgrepPatternTooLarge = fmt.Errorf("search patterns exceed %d bytes after translation. Run smaller searches separately", maxExpansionBytes)

func ripgrepPattern(patterns []string, fixed, multiline bool) (string, error) {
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
	if !multiline && containsNewlineLiteral(parsed) {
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
		if slices.Contains(expression.Rune, '\n') {
			return true
		}
	}
	return slices.ContainsFunc(expression.Sub, containsNewlineLiteral)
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

// Rust regex reads every unescaped brace outside a class as a counted
// repetition, where Go would read an invalid one as literal text.
func ripgrepCountedRepetition(rest string) error {
	before, _, ok := strings.Cut(rest, "}")
	if !ok {
		if rest == "" || rest[0] < '0' || rest[0] > '9' {
			return errors.New("repetition quantifier expects a valid decimal. Escape a literal brace as \\{")
		}
		return errors.New("unclosed counted repetition. Escape a literal brace as \\{")
	}
	low, high, _ := strings.Cut(before, ",")
	for _, bound := range []string{low, high} {
		for j := 0; j < len(bound); j++ {
			if bound[j] < '0' || bound[j] > '9' {
				return errors.New("repetition quantifier expects a valid decimal. Escape a literal brace as \\{")
			}
		}
	}
	if low == "" {
		return errors.New("repetition quantifier expects a valid decimal. Escape a literal brace as \\{")
	}
	return nil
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
	inClass, firstMember, markers := false, 0, 0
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
		if pattern[i] == '{' && !inClass {
			if err := ripgrepCountedRepetition(pattern[i+1:]); err != nil {
				return "", err
			}
			continue
		}
		if pattern[i] != '\\' || i+1 == len(pattern) {
			continue
		}
		i++
		escape := pattern[i]
		if strings.IndexByte("pPx", escape) >= 0 && i+1 < len(pattern) && pattern[i+1] == '{' {
			// Skip the braces of \p{...} and \x{...}, which are not repetitions.
			if close := strings.IndexByte(pattern[i+1:], '}'); close >= 0 {
				i += close + 1
			}
			continue
		}
		if !inClass {
			// ripgrep 14 and later spell word-start and word-end assertions
			// as \< and \>, or \b{start} and \b{end}.
			kind, end := noAssertion, i+1
			switch {
			case escape == '<' || strings.HasPrefix(pattern[i:], "b{start}"):
				kind = wordStartAssertion
			case escape == '>' || strings.HasPrefix(pattern[i:], "b{end}"):
				kind = wordEndAssertion
			case escape == 'b':
				kind = wordBoundaryAssertion
			case escape == 'B':
				kind = notWordBoundaryAssertion
			}
			if escape == 'b' && (kind == wordStartAssertion || kind == wordEndAssertion) {
				end = i + strings.IndexByte(pattern[i:], '}') + 1
			}
			if kind != noAssertion {
				markers++
				if err := replace(i-1, end, wordMarker(kind, markers)); err != nil {
					return "", err
				}
				i = end - 1
				continue
			}
		}
		switch {
		case escape >= '0' && escape <= '9':
			return "", errors.New("regex backreferences and octal escapes are unsupported. Use -F to match the escape literally, or use \\x{...} for a character value")
		case escape == 'Q' || escape == 'E':
			return "", errors.New("regex quoting escapes are unsupported. Use -F to search for literal text")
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
