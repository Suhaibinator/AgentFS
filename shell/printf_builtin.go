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
			var err error
			output, consumed, _, err = p.escape(format, false)
			if err != nil {
				return false, err
			}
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
		decoded, stop, err := p.escapedOperand(ctx, value)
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
		if p.utf8Locale() {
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

func (p *printfRun) escapedOperand(ctx context.Context, s string) (string, bool, error) {
	var out strings.Builder
	// In the C locale, re-escaping a non-ASCII code point can produce
	// more bytes than its original spelling (for example, \u80).
	appendText := func(text string) error {
		if len(text) > maxPrintfFieldBytes-out.Len() {
			return fmt.Errorf("%w: printf field exceeds %d bytes", ErrIntermediateLimit, maxPrintfFieldBytes)
		}
		out.WriteString(text)
		return nil
	}
	for len(s) > 0 {
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		literal, _, escaped := strings.Cut(s, "\\")
		if err := appendText(literal); err != nil {
			return "", false, err
		}
		if !escaped {
			break
		}
		value, size, stop, err := p.escape(s[len(literal):], true)
		if err != nil {
			return "", false, err
		}
		if stop {
			return out.String(), true, nil
		}
		if err := appendText(value); err != nil {
			return "", false, err
		}
		s = s[len(literal)+size:]
	}
	return out.String(), false, nil
}

// printf octal escapes accept three digits, with an optional leading zero
// inside a %b operand. Only %b treats \c as an early end to the command.
func (p *printfRun) escape(s string, operand bool) (string, int, bool, error) {
	if len(s) == 1 {
		return s, 1, false, nil
	}
	switch ch := s[1]; {
	case !operand && ch == '%':
		// A backslash does not quote a conversion in the format. Leave the
		// percent for the format scanner.
		return s[:1], 1, false, nil
	case ch == 'c':
		if operand {
			return "", 2, true, nil
		}
		return s[:2], 2, false, nil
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
		return string([]byte{value}), end, false, nil
	case ch == 'x' || ch == 'u' || ch == 'U':
		limit := 2
		if ch == 'u' {
			limit = 4
		} else if ch == 'U' {
			limit = 8
		}
		end := 2
		for end < len(s) && end < 2+limit && strings.IndexByte("0123456789abcdefABCDEF", s[end]) >= 0 {
			end++
		}
		if end == 2 {
			name := "unicode"
			if ch == 'x' {
				name = "hex"
			}
			err := writeText(p.call.Stderr, fmt.Sprintf("bash: line %d: printf: missing %s digit for %s\n", max(1, p.call.line), name, s[:2]))
			return s[:2], 2, false, err
		}
		value, _ := strconv.ParseUint(s[2:end], 16, 32)
		if ch == 'x' {
			return string([]byte{byte(value)}), end, false, nil
		}
		return p.unicodeEscape(rune(value)), end, false, nil
	default:
		escaped, _ := echoEscapes(s[:2])
		return escaped, 2, false, nil
	}
}

func (p *printfRun) utf8Locale() bool {
	return p.call.FS == nil || usesUTF8Locale(p.call.FS.State.Env)
}

func (p *printfRun) unicodeEscape(r rune) string {
	switch {
	case r < 0:
		return ""
	case r >= utf8.RuneSelf && !p.utf8Locale():
		// In the C locale Bash re-escapes non-ASCII values.
		if r <= 0xffff {
			return fmt.Sprintf(`\u%04X`, r)
		}
		return fmt.Sprintf(`\U%08X`, r)
	case utf8.ValidRune(r):
		return string(r)
	}
	// Bash's encoder also emits byte sequences for surrogate values and
	// historical 31-bit code points, which Go would replace with U+FFFD.
	width := 3
	for int64(r) >= 1<<(5*width+1) {
		width++
	}
	var data [6]byte
	for i := width - 1; i > 0; i-- {
		data[i] = 0x80 | byte(r)&0x3f
		r >>= 6
	}
	data[0] = 0xff<<(8-width) | byte(r)
	return string(data[:width])
}
