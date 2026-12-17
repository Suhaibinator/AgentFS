package shell

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// A field can add padding without consuming an input of comparable size.
// Keep each conversion within the same bounds as a shell word expansion.
const maxPrintfFieldBytes = maxExpansionBytes

type printfField struct {
	verb      byte
	flags     string
	width     int
	precision int // -1 means omitted
	widthArg  bool
	precArg   bool
}

func printfBuiltin(ctx context.Context, c *Call) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	args := c.Args
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	} else if len(args) > 0 && len(args[0]) > 1 && args[0][0] == '-' {
		return usageErrorf("unsupported option %q", args[0])
	}
	if len(args) == 0 {
		return usageErrorf("expected a format")
	}
	p := printfRun{call: c, args: args[1:]}
	for {
		start := len(p.args)
		stop, err := p.format(ctx, args[0])
		if err != nil {
			return err
		}
		if stop || len(p.args) == 0 || len(p.args) == start {
			return Exit(p.status)
		}
	}
}

type printfRun struct {
	call   *Call
	args   []string
	status int
}

func (p *printfRun) format(ctx context.Context, format string) (bool, error) {
	for len(format) > 0 {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		var output string
		var consumed int
		var stop bool
		switch format[0] {
		case '\\':
			output, consumed, _ = printfEscape(format, false)
		case '%':
			if strings.HasPrefix(format, "%%") {
				output, consumed = "%", 2
				break
			}
			field, size, err := parsePrintfField(format[1:])
			if err != nil {
				return false, err
			}
			consumed = size + 1
			output, stop, err = p.render(ctx, field)
			if err != nil {
				return false, err
			}
		default:
			consumed = strings.IndexAny(format, `\%`)
			if consumed < 0 {
				consumed = len(format)
			}
			output = format[:consumed]
		}
		if err := writeText(p.call.Stdout, output); err != nil || stop {
			return stop, err
		}
		format = format[consumed:]
	}
	return false, nil
}

func parsePrintfField(s string) (printfField, int, error) {
	var f printfField
	f.precision = -1
	i := 0
	for i < len(s) && strings.IndexByte("-+ #0", s[i]) >= 0 {
		i++
	}
	f.flags = s[:i]
	readSize := func() (value int, fromArg bool, err error) {
		if i < len(s) && s[i] == '*' {
			i++
			return 0, true, nil
		}
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			value = value*10 + int(s[i]-'0')
			if value > maxPrintfFieldBytes {
				return 0, false, printfSizeError()
			}
			i++
		}
		return value, false, nil
	}
	var err error
	f.width, f.widthArg, err = readSize()
	if err != nil {
		return f, 0, err
	}
	if i < len(s) && s[i] == '.' {
		i++
		f.precision, f.precArg, err = readSize()
		if err != nil {
			return f, 0, err
		}
	}
	if i == len(s) {
		return f, 0, usageErrorf("incomplete conversion specifier")
	}
	f.verb = s[i]
	if strings.IndexByte("bcsdiuoxX", f.verb) < 0 {
		return f, 0, usageErrorf("unsupported conversion %%%c", f.verb)
	}
	return f, i + 1, nil
}

func printfSizeError() error {
	return usageErrorf("field width or precision exceeds %d bytes", maxPrintfFieldBytes)
}

func (p *printfRun) next() string {
	if len(p.args) == 0 {
		return ""
	}
	value := p.args[0]
	p.args = p.args[1:]
	return value
}

func (p *printfRun) render(ctx context.Context, f printfField) (string, bool, error) {
	if f.widthArg {
		width, err := p.dynamicSize()
		if err != nil {
			return "", false, err
		}
		if width < 0 {
			f.flags += "-"
			width = -width
		}
		f.width = width
	}
	if f.precArg {
		precision, err := p.dynamicSize()
		if err != nil {
			return "", false, err
		}
		f.precision = max(-1, precision)
	}
	value := p.next()
	switch f.verb {
	case 's':
		return f.text(value), false, nil
	case 'c':
		if value == "" {
			value = "\x00"
		}
		value = value[:1]
		f.precision = -1
		return f.text(value), false, nil
	case 'b':
		decoded, stop, err := printfEscapedOperand(ctx, value)
		return f.text(decoded), stop, err
	default:
		n, err := p.number(value, f.verb != 'd' && f.verb != 'i')
		if err != nil {
			return "", false, err
		}
		return f.integer(n), false, nil
	}
}

func (p *printfRun) dynamicSize() (int, error) {
	value, err := p.number(p.next(), false)
	if err != nil {
		return 0, err
	}
	size := int64(value)
	if size > maxPrintfFieldBytes || size < -maxPrintfFieldBytes {
		return 0, printfSizeError()
	}
	return int(size), nil
}

func (p *printfRun) number(raw string, unsigned bool) (uint64, error) {
	if raw == "" {
		return 0, nil
	}
	if raw[0] == '\'' || raw[0] == '"' {
		if len(raw) == 1 {
			return 0, nil
		}
		if p.call.FS != nil && usesUTF8Locale(p.call.FS.State.Env) {
			if r, width := utf8.DecodeRuneInString(raw[1:]); width > 1 {
				return uint64(r), nil
			}
		}
		return uint64(raw[1]), nil
	}
	s := strings.TrimLeft(raw, " \t\r\n\v\f")
	negative := strings.HasPrefix(s, "-")
	if negative || strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	base := 10
	switch {
	case strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X"):
		base, s = 16, s[2:]
	case strings.HasPrefix(s, "0b") || strings.HasPrefix(s, "0B"):
		base, s = 2, s[2:]
	case len(s) > 1 && s[0] == '0':
		base = 8
	}

	// Bash's strtoimax/strtoumax conversions keep the valid prefix of a
	// malformed number. Range errors clamp the value but do not set $?.
	end := 0
	for end < len(s) {
		digit := strings.IndexByte("0123456789abcdef", s[end])
		if digit < 0 && s[end] >= 'A' && s[end] <= 'F' {
			digit = int(s[end]-'A') + 10
		}
		if digit < 0 || digit >= base {
			break
		}
		end++
	}
	value, err := strconv.ParseUint(s[:end], base, 64)
	limit := uint64(1<<63 - 1)
	if negative {
		limit++
	}
	overflow := end > 0 && err != nil
	if !unsigned && value > limit {
		value, overflow = limit, true
	}
	if negative && !(unsigned && overflow) {
		value = -value
	}
	line := max(1, p.call.line)
	switch {
	case end == 0 || end != len(s):
		p.status = 1
		kind := ""
		if strings.HasPrefix(raw, "0x") {
			kind = "hex "
		} else if len(raw) > 1 && raw[0] == '0' && raw[1] >= '0' && raw[1] <= '9' {
			kind = "octal "
		}
		return value, writeText(p.call.Stderr, fmt.Sprintf("bash: line %d: printf: %s: invalid %snumber\n", line, raw, kind))
	case overflow:
		return value, writeText(p.call.Stderr, fmt.Sprintf("bash: line %d: printf: warning: %s: Numerical result out of range\n", line, raw))
	}
	return value, nil
}

func (f printfField) text(s string) string {
	if f.precision >= 0 && len(s) > f.precision {
		s = s[:f.precision]
	}
	return f.pad("", s, false)
}

func (f printfField) integer(n uint64) string {
	base, prefix := 10, ""
	switch f.verb {
	case 'd', 'i':
		switch {
		case int64(n) < 0:
			n, prefix = -n, "-"
		case strings.Contains(f.flags, "+"):
			prefix = "+"
		case strings.Contains(f.flags, " "):
			prefix = " "
		}
	case 'o':
		base = 8
	case 'x', 'X':
		base = 16
		if n != 0 && strings.Contains(f.flags, "#") {
			prefix = "0x"
		}
	}
	digits := strconv.FormatUint(n, base)
	if n == 0 && f.precision == 0 {
		digits = ""
	}
	if f.precision > len(digits) {
		digits = strings.Repeat("0", f.precision-len(digits)) + digits
	}
	if base == 8 && strings.Contains(f.flags, "#") && !strings.HasPrefix(digits, "0") {
		digits = "0" + digits
	}
	if f.verb == 'X' {
		prefix, digits = strings.ToUpper(prefix), strings.ToUpper(digits)
	}
	return f.pad(prefix, digits, f.precision < 0 && strings.Contains(f.flags, "0"))
}

func (f printfField) pad(prefix, value string, zeros bool) string {
	padding := f.width - len(prefix) - len(value)
	if padding <= 0 {
		return prefix + value
	}
	if strings.Contains(f.flags, "-") {
		return prefix + value + strings.Repeat(" ", padding)
	}
	if zeros {
		return prefix + strings.Repeat("0", padding) + value
	}
	return strings.Repeat(" ", padding) + prefix + value
}

func printfEscapedOperand(ctx context.Context, s string) (string, bool, error) {
	var out strings.Builder
	for len(s) > 0 {
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		i := strings.IndexByte(s, '\\')
		if i < 0 {
			out.WriteString(s)
			break
		}
		out.WriteString(s[:i])
		escaped, size, stop := printfEscape(s[i:], true)
		if stop {
			return out.String(), true, nil
		}
		out.WriteString(escaped)
		s = s[i+size:]
	}
	return out.String(), false, nil
}

// printf octal escapes accept three digits, with an optional leading zero
// inside a %b operand. Only %b treats \c as an early end to the command.
func printfEscape(s string, operand bool) (string, int, bool) {
	if len(s) == 1 {
		return s, 1, false
	}
	switch ch := s[1]; {
	case !operand && ch == '%':
		// A backslash does not quote a conversion in the format. Leave the
		// percent for the format scanner.
		return s[:1], 1, false
	case ch == 'c':
		if operand {
			return "", 2, true
		}
		return s[:2], 2, false
	case ch >= '0' && ch <= '7':
		end, limit := 1, 4
		if operand && ch == '0' {
			limit++
		}
		var value byte
		for end < len(s) && end < limit && s[end] >= '0' && s[end] <= '7' {
			value = value*8 + (s[end] - '0')
			end++
		}
		return string([]byte{value}), end, false
	case ch == 'x':
		end := 2
		for end < len(s) && end < 4 && strings.IndexByte("0123456789abcdefABCDEF", s[end]) >= 0 {
			end++
		}
		escaped, _ := echoEscapes(s[:end])
		return escaped, end, false
	default:
		escaped, _ := echoEscapes(s[:2])
		return escaped, 2, false
	}
}
