package shell

import (
	"context"
	"strconv"
)

// Column numbers and byte offsets are in bytes, even in UTF-8 mode.
// A whole-line result uses the offset of its line. -o uses the match.
func (o *textSearch) matchPrefix(header string, line, column, offset int) string {
	if o.flags['n'] {
		header += strconv.Itoa(line+1) + ":"
	}
	if o.column && column >= 0 {
		header += strconv.Itoa(column+1) + ":"
	}
	if o.flags['b'] {
		header += strconv.Itoa(offset) + ":"
	}
	return header
}

func (o *textSearch) printMatches(ctx context.Context, pattern *lineRegexp, text, header string, line, offset int, ripgrep bool, output func(string) error) (bool, error) {
	printed := false
	for start, end := range pattern.matchOffsets(ctx, text) {
		if start == end && !ripgrep {
			continue
		}
		body, pos := text, offset
		if o.flags['o'] {
			body = text[start:end]
			pos += start
		}
		printed = true
		if err := output(o.matchPrefix(header, line, start, pos) + body + "\n"); err != nil {
			return printed, err
		}
		if !o.flags['o'] && !o.vimgrep {
			break
		}
	}
	return printed, ctx.Err()
}

// Emit headings only for files that actually produce output.
func headingOutput(write func(string) error, name string, previous *bool) func(string) error {
	first := true
	return func(value string) error {
		if first {
			first = false
			if *previous {
				name = "\n" + name
			}
			*previous = true
			if err := write(name); err != nil {
				return err
			}
		}
		return write(value)
	}
}
