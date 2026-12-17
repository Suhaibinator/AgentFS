package shell

import (
	"strconv"
	"strings"
)

// Ripgrep accepts byte escapes in printer separators. Unknown escapes,
// including a final backslash or an incomplete hex escape, stay literal.
func searchSeparator(value string) string {
	if !strings.Contains(value, "\\") {
		return value
	}
	var out strings.Builder
	for len(value) > 0 {
		prefix, tail, ok := strings.Cut(value, "\\")
		out.WriteString(prefix)
		if !ok {
			break
		}
		if tail == "" {
			out.WriteByte('\\')
			break
		}
		value = tail[1:]
		switch tail[0] {
		case '0':
			out.WriteByte(0)
		case 'n':
			out.WriteByte('\n')
		case 'r':
			out.WriteByte('\r')
		case 't':
			out.WriteByte('\t')
		case '\\':
			out.WriteByte('\\')
		default:
			if tail[0] == 'x' && len(tail) >= 3 {
				if b, err := strconv.ParseUint(tail[1:3], 16, 8); err == nil {
					out.WriteByte(byte(b))
					value = tail[3:]
					continue
				}
			}
			out.WriteByte('\\')
			out.WriteByte(tail[0])
		}
	}
	return out.String()
}

func (o *textSearch) displayPath(name string) string {
	if o.pathSeparator == "" || o.json {
		return name
	}
	return strings.ReplaceAll(name, "/", o.pathSeparator)
}
