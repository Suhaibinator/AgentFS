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
	"unicode/utf8"
)

var ripgrepPatternTooLarge = fmt.Errorf("search patterns exceed %d bytes after translation. Run smaller searches separately", maxExpansionBytes)

func (o *textSearch) ripgrepPattern(patterns []string) (string, error) {
	defaultBytes := o.byteMode
	remaining := maxExpansionBytes
	alternatives := make([]string, 0, len(patterns))
	at := len("(?:")
	for n, pattern := range patterns {
		start := at
		at += len(pattern) + len(")|(?:")
		remaining -= len("(?:)|")
		if len(pattern) > remaining {
			return "", ripgrepPatternTooLarge
		}
		if o.flags['F'] {
			pattern = regexp.QuoteMeta(pattern)
			if o.byteMode {
				pattern, _ = encodeByteInput(pattern, false, rawByteBias)
			}
		} else {
			value, raw := leadingUnicodeMode(pattern, defaultBytes)
			if n != 0 && raw != o.byteMode {
				return "", errors.New("cannot mix byte and Unicode patterns in one search")
			}
			o.byteMode = raw
			start += len(pattern) - len(value)
			var err error
			pattern, err = ripgrepEscapes(value, remaining, o.flags['i'], raw)
			if issue, ok := errors.AsType[regexProblem](err); ok {
				return "", regexDiagnostic(patterns, start+issue.at, issue.width, issue.message)
			}
			if _, ok := errors.AsType[*syntax.Error](err); ok {
				return "", ripgrepSyntaxError(patterns, err)
			}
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
		return "", ripgrepSyntaxError(patterns, err)
	}
	if o.recordEnd == "\x00" {
		if !o.flags['U'] && containsLiteral(parsed, 0) {
			return "", errors.New(strings.Replace(unsupportedRipgrepMultiline.Error(), `\n`, `\0`, 1))
		}
		return pattern, nil
	}
	if o.crlf && !o.flags['U'] && containsLiteral(parsed, '\r') {
		return "", errors.New(strings.Replace(unsupportedRipgrepMultiline.Error(), `\n`, `\r`, 1))
	}
	if !o.flags['U'] && containsLiteral(parsed, '\n') {
		return "", unsupportedRipgrepMultiline
	}
	if !o.flags['a'] && containsLiteral(parsed, 0) {
		return "", errors.New(`pattern contains "\0" but it is impossible to match

Consider enabling text mode with the --text flag (or -a for short). Otherwise,
binary detection is enabled and matching a NUL byte is impossible.`)
	}
	return pattern, nil
}

// Parsing combines compatible literal alternatives into character classes.
// A class containing other characters can still match within an input line.
func containsLiteral(expression *syntax.Regexp, literal rune) bool {
	if expression.Op == syntax.OpRepeat && expression.Max == 0 {
		return false
	}
	if expression.Op == syntax.OpLiteral {
		if slices.Contains(expression.Rune, literal) {
			return true
		}
	}
	return slices.ContainsFunc(expression.Sub, func(sub *syntax.Regexp) bool { return containsLiteral(sub, literal) })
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
func ripgrepCountedRepetition(pattern string, start int) (int, string, error) {
	i := start + 1
	skipSpace := func() {
		for i < len(pattern) && strings.ContainsRune(" \t\r\n", rune(pattern[i])) {
			i++
		}
	}
	number := func() string {
		begin := i
		for i < len(pattern) && pattern[i] >= '0' && pattern[i] <= '9' {
			i++
		}
		return pattern[begin:i]
	}
	const decimal = "repetition quantifier expects a valid decimal"
	skipSpace()
	low := number()
	if low == "" {
		return 0, "", regexProblem{i, 1, decimal}
	}
	skipSpace()
	bounds := low
	if i < len(pattern) && pattern[i] == ',' {
		i++
		skipSpace()
		high := number()
		if high == "" && (i == len(pattern) || pattern[i] != '}') {
			return 0, "", regexProblem{i, 1, decimal}
		}
		bounds += "," + high
		skipSpace()
	}
	if i == len(pattern) || pattern[i] != '}' {
		return 0, "", regexProblem{start, i - start, "unclosed counted repetition"}
	}
	return i + 1, "{" + bounds + "}", nil
}

// Validate escape syntax and translate Unicode escapes into Go spellings.
func ripgrepEscapes(pattern string, limit int, fold, raw bool) (string, error) {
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
	parser := classParser{pattern: pattern, fold: fold, raw: raw, budget: limit}
	var folds []bool
	for i := 0; i < len(pattern); i++ {
		if raw && pattern[i] >= utf8.RuneSelf {
			if inClass {
				return "", regexProblem{i, 1, "Unicode not allowed here"}
			}
			_, size := utf8.DecodeRuneInString(pattern[i:])
			if err := replace(i, i+size, rawByteLiteral(pattern[i:i+size])); err != nil {
				return "", err
			}
			i += size - 1
			continue
		}
		if pattern[i] == '[' {
			if !inClass {
				inClass, firstMember = true, i+1
				if firstMember < len(pattern) && pattern[firstMember] == '^' {
					firstMember++
				}
				next := classDelimiter(pattern, firstMember, true)
				if next < len(pattern) && pattern[next] != ']' {
					set, end, err := parser.parse(i, 1)
					if err != nil {
						return "", err
					}
					expression := &syntax.Regexp{Op: syntax.OpCharClass, Rune: set}
					if err := replace(i, end, expression.String()); err != nil {
						return "", err
					}
					i, inClass = end-1, false
				} else if strings.HasPrefix(pattern[firstMember:], "--") {
					// Rust regex treats every leading hyphen as a literal.
					end := len(pattern) - len(strings.TrimLeft(pattern[firstMember:], "-"))
					if err := replace(firstMember, end, `\-`); err != nil {
						return "", err
					}
					i = end - 1
				}
				continue
			}
			if strings.HasPrefix(pattern[i:], "[:") {
				if close := strings.Index(pattern[i+2:], ":]"); close >= 0 {
					i += close + 3
					continue
				}
			}
		}
		if inClass && pattern[i] == ']' && i != firstMember {
			inClass = false
		}
		if pattern[i] == ')' && !inClass && len(folds) > 0 {
			parser.fold, folds = folds[len(folds)-1], folds[:len(folds)-1]
		}
		if pattern[i] == '(' && !inClass {
			before := parser.fold
			parser.fold = classFold(before, pattern[i:])
			// A flag-only group such as (?i) affects the enclosing group.
			if strings.HasPrefix(pattern[i:], "(?") {
				rest := strings.TrimLeft(pattern[i+2:], "imsU-")
				if len(rest) > 0 && rest[0] == ')' {
					before = parser.fold
				}
			}
			folds = append(folds, before)
			for _, prefix := range []string{"(?=", "(?!", "(?<=", "(?<!"} {
				if strings.HasPrefix(pattern[i:], prefix) {
					return "", regexProblem{i, len(prefix), "look-around, including look-ahead and look-behind, is not supported" + pcreHint}
				}
			}
		}
		if pattern[i] == '{' && !inClass {
			end, bounds, err := ripgrepCountedRepetition(pattern, i)
			if err != nil {
				return "", err
			}
			if pattern[i:end] != bounds {
				if err := replace(i, end, bounds); err != nil {
					return "", err
				}
			}
			i = end - 1
			continue
		}
		if pattern[i] != '\\' || i+1 == len(pattern) {
			continue
		}
		i++
		escape := pattern[i]
		if raw {
			value, end, err := rawEscape(pattern, i, inClass)
			if err != nil {
				return "", err
			}
			if end > i {
				if err := replace(i-1, end, value); err != nil {
					return "", err
				}
				i = end - 1
				continue
			}
		}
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
			case strings.HasPrefix(pattern[i:], "b{start-half}"):
				kind = previousNonWordAssertion
			case strings.HasPrefix(pattern[i:], "b{end-half}"):
				kind = nextNonWordAssertion
			case escape == 'b':
				kind = wordBoundaryAssertion
			case escape == 'B':
				kind = notWordBoundaryAssertion
			}
			if escape == 'b' && kind != wordBoundaryAssertion {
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
			return "", regexProblem{i - 1, 2, "backreferences are not supported" + pcreHint}
		case escape == 'Q' || escape == 'E':
			return "", regexProblem{i - 1, 2, "unrecognized escape sequence"}
		}
		if replacement, ok := ripgrepShorthand(escape, inClass); ok && !raw {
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
