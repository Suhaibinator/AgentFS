package shell

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// Use one private-use rune per high byte. This keeps ranges ordered, and
// prevents Go's case folding from treating raw bytes as Latin-1 letters.
const rawByteBias = 0xe000 - utf8.RuneSelf

func rawByteLiteral(text string) string {
	encoded, _ := encodeByteInput(text, false, rawByteBias)
	// A repetition applies to the complete literal, even in byte mode.
	return "(?:" + encoded + ")"
}

// The regex engine uses a single input alphabet for the entire search.
// Recognize a leading switch or an outer group enclosing the full pattern.
// Keep nested switches for the parser to reject rather than silently
// extending a local flag to the surrounding expression.
func leadingUnicodeMode(pattern string, raw bool) (string, bool) {
	for {
		switch {
		case strings.HasPrefix(pattern, "(?-u)"):
			pattern, raw = pattern[5:], true
		case strings.HasPrefix(pattern, "(?u)"):
			pattern, raw = pattern[4:], false
		case strings.HasPrefix(pattern, "(?-u:") || strings.HasPrefix(pattern, "(?u:"):
			head, body, _ := strings.Cut(pattern, ":")
			if !enclosesPattern(body) {
				return pattern, raw
			}
			return "(?:" + body, head == "(?-u"
		default:
			return pattern, raw
		}
	}
}

func enclosesPattern(body string) bool {
	depth, brackets := 1, 0
	for i := 0; i < len(body); i++ {
		switch body[i] {
		case '\\':
			i++
		case '[':
			brackets++
		case ']':
			if brackets > 0 {
				brackets--
			}
		case '(':
			if brackets == 0 {
				depth++
			}
		case ')':
			if brackets == 0 {
				depth--
				if depth == 0 {
					return i == len(body)-1
				}
			}
		}
	}
	return false
}

// rawEscape translates escapes whose meaning changes with --no-unicode.
// A zero end offset leaves the escape to the regular expression parser.
func rawEscape(pattern string, i int, inClass bool) (string, int, error) {
	escape := pattern[i]
	switch escape {
	case 's', 'S':
		// Include vertical tab along with the other ASCII spaces.
		value := "[:space:]"
		if escape == 'S' {
			value = "[:^space:]"
		}
		if !inClass {
			value = "[" + value + "]"
		}
		return value, i + 1, nil
	case 'p', 'P', 'x', 'u', 'U':
	default:
		return "", 0, nil
	}

	start := i + 1
	end := start + 2
	braced := start < len(pattern) && pattern[start] == '{'
	if braced {
		start++
		close := strings.IndexByte(pattern[start:], '}')
		if close < 0 {
			return "", 0, nil
		}
		end = start + close + 1
	} else if escape == 'u' {
		end = start + 4
	} else if escape == 'U' {
		end = start + 8
	} else if escape == 'p' || escape == 'P' {
		end = start + 1
	}
	if end > len(pattern) {
		return "", 0, nil
	}
	disallowed := regexProblem{i - 1, end - i + 1, "Unicode not allowed here"}
	if escape == 'p' || escape == 'P' {
		return "", 0, disallowed
	}
	digits := pattern[start:end]
	if braced {
		digits = digits[:len(digits)-1]
	}
	value, err := strconv.ParseUint(digits, 16, 32)
	if err != nil || value < utf8.RuneSelf || !utf8.ValidRune(rune(value)) {
		return "", 0, nil
	}
	// Only an unbraced, two-digit \xNN escape denotes a single byte.
	if escape == 'x' && !braced {
		return string(rune(value) + rawByteBias), end, nil
	}
	if inClass {
		return "", 0, disallowed
	}
	return rawByteLiteral(string(rune(value))), end, nil
}
