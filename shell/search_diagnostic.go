package shell

import (
	"errors"
	"fmt"
	"regexp/syntax"
	"strings"
	"unicode/utf8"
)

const pcreHint = `

Consider enabling PCRE2 with the --pcre2 flag, which can handle backreferences
and look-around.`

// Render only the original pattern. The translated Go expression may
// contain private capture names and expanded Unicode character ranges.
func regexDiagnostic(patterns []string, at, width int, message string) error {
	raw := "(?:" + strings.Join(patterns, ")|(?:") + ")"
	at = min(max(0, at), len(raw))
	indent := strings.Repeat(" ", utf8.RuneCountInString(raw[:at]))
	marker := strings.Repeat("^", max(1, min(width, len(raw)-at)))
	return fmt.Errorf("regex parse error:\n    %s\n    %s%s\nerror: %s", raw, indent, marker, message)
}

type regexProblem struct {
	at, width int
	message   string
}

func (e regexProblem) Error() string { return e.message }

func ripgrepSyntaxError(patterns []string, err error) error {
	e, ok := errors.AsType[*syntax.Error](err)
	if !ok {
		return errors.New("invalid regular expression")
	}
	raw := "(?:" + strings.Join(patterns, ")|(?:") + ")"
	at, width := strings.Index(raw, e.Expr), utf8.RuneCountInString(e.Expr)
	message := "invalid regular expression"
	switch e.Code {
	case syntax.ErrMissingBracket:
		if at < 0 {
			at = strings.LastIndex(raw, "[")
		}
		width, message = 1, "unclosed character class"
	case syntax.ErrMissingParen:
		at, width, message = 0, 1, "unclosed group"
	case syntax.ErrUnexpectedParen:
		at, width, message = len(raw)-1, 1, "unopened group"
	case syntax.ErrMissingRepeatArgument:
		message = "repetition operator missing expression"
	case syntax.ErrInvalidRepeatSize:
		message = "invalid repetition count range, the start must be <= the end"
	case syntax.ErrInvalidCharRange:
		if strings.HasPrefix(e.Expr, `\p`) || strings.HasPrefix(e.Expr, `\P`) {
			message = "Unicode property not found"
		} else {
			message = "invalid character class range, the start must be <= the end"
		}
	case syntax.ErrInvalidEscape:
		message = "unrecognized escape sequence"
		if strings.HasPrefix(e.Expr, `\x`) {
			at, width, message = at+len(e.Expr)-1, 1, "invalid hexadecimal digit"
		}
	case syntax.ErrInvalidPerlOp:
		at, width, message = at+len(e.Expr)-1, 1, "unrecognized flag"
	case syntax.ErrLarge:
		return ripgrepPatternTooLarge
	}
	return regexDiagnostic(patterns, at, width, message)
}

func grepSyntaxError(pattern string, err error) error {
	message := err.Error()
	switch {
	case errors.Is(err, errRegexTrailingBackslash):
		return errors.New("Trailing backslash")
	case errors.Is(err, errUnmatchedBracket) && strings.HasSuffix(pattern, "["):
		return errors.New("Invalid regular expression")
	case strings.HasPrefix(message, "regex backreferences"):
		return errors.New("Invalid back reference")
	case strings.HasPrefix(message, "invalid character class name"):
		return errors.New("Invalid character class name")
	case strings.HasPrefix(message, "invalid content of"):
		return errors.New(`Invalid content of \{\}`)
	case strings.HasPrefix(message, "unmatched \\{"):
		return errors.New(`Unmatched \{`)
	case strings.HasPrefix(message, "invalid "), strings.HasPrefix(message, "unmatched "):
		return errors.New(strings.ToUpper(message[:1]) + message[1:])
	}
	return err
}
