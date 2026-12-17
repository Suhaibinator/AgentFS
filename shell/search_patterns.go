package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"
)

// Keep -e and -f in argument order. Ripgrep prefers the first alternative
// when several match at the same position.
type patternSource struct {
	value string
	file  bool
}

func (o *textSearch) loadPatterns(ctx context.Context, c *Call, rg bool) (patterns []string, usedStdin bool, err error) {
	budget := maxExpansionBytes
	for _, src := range o.sources {
		if !src.file {
			patterns = append(patterns, src.value)
			continue
		}
		name := src.value
		var data []byte
		if name == "-" {
			if usedStdin && rg {
				return nil, false, errors.New("error reading -f/--file from stdin: stdin has already been consumed")
			}
			usedStdin = true
			name = "<stdin>"
			if c.Stdin != nil {
				data, err = io.ReadAll(io.LimitReader(textContextReader{ctx, c.Stdin}, int64(budget)+1))
			}
		} else {
			data, err = readTextFile(ctx, c.FS, name)
		}
		if err != nil {
			if rg && errors.Is(err, syscall.EISDIR) {
				return nil, false, fmt.Errorf("%s:Is a directory (os error 21)", name)
			}
			return nil, false, searchDiagnostic(rg, false, name, err)
		}
		for line := 1; len(data) != 0; line++ {
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
			raw, rest, terminated := bytes.Cut(data, []byte{'\n'})
			data = rest
			if rg && terminated {
				raw = bytes.TrimSuffix(raw, []byte{'\r'})
			}
			// Include per-pattern overhead so a file full of empty lines
			// cannot produce an unbounded slice of alternatives.
			budget -= len(raw) + len("(?:)|")
			if budget < 0 {
				return nil, false, errors.New("pattern file too large")
			}
			if rg && !utf8.Valid(raw) {
				return nil, false, invalidPatternBytes(name, line, raw)
			}
			patterns = append(patterns, string(raw))
		}
	}
	if rg && usedStdin && slices.Contains(o.paths, "-") {
		return nil, false, errors.New("error: attempted to read patterns from stdin while also searching stdin")
	}
	if o.flags['S'] {
		o.flags['i'] = smartIgnoreCase(patterns, o.flags['F'])
	}
	return patterns, usedStdin, nil
}

func invalidPatternBytes(name string, line int, raw []byte) error {
	var escaped strings.Builder
	offset := -1
	for pos := 0; pos < len(raw); {
		r, width := utf8.DecodeRune(raw[pos:])
		if r == utf8.RuneError && width == 1 {
			if offset < 0 {
				offset = pos
			}
			fmt.Fprintf(&escaped, "\\x%02X", raw[pos])
		} else if r < 32 || r == 127 {
			fmt.Fprintf(&escaped, "\\x%02X", r)
		} else {
			escaped.WriteRune(r)
		}
		pos += width
	}
	return fmt.Errorf(`%s:%d: found invalid UTF-8 in pattern at byte offset %d: %s (disable Unicode mode and use hex escape sequences to match arbitrary bytes in a pattern, e.g., '(?-u)\xFF')`, name, line, offset, &escaped)
}
