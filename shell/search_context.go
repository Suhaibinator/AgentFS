package shell

import (
	"bytes"
	"context"
	"strconv"
	"strings"
)

// contextLines walks back only through the unprinted part of this input.
// A huge -B value never causes a proportional allocation. The group marker
// spans inputs, but the cursor and pending after-context belong to one file.
type contextLines struct {
	json              *jsonReport
	options           *textSearch
	data              []byte
	last, after       int
	printed           *bool
	header, separator string
	numbers, offsets  bool
	output            func(string) error
}

func (c *contextLines) line(i int, b []byte, offset int) error {
	c.last = i
	if c.json != nil {
		return c.json.record("context", i, offset, offset+len(b)+1, false)
	}
	prefix := c.header
	if c.numbers {
		prefix += strconv.Itoa(i+1) + "-"
	}
	if c.offsets {
		prefix += strconv.Itoa(offset) + "-"
	}
	return c.output(prefix + c.options.lineBody(string(b), offset+len(b) < len(c.data), true) + c.options.recordEnd)
}

func (c *contextLines) before(ctx context.Context, i, offset, n int) error {
	start, first := offset, i
	for first > c.last+1 && i-first < n {
		if err := ctx.Err(); err != nil {
			return err
		}
		start = bytes.LastIndexByte(c.data[:start-1], c.options.recordEnd[0]) + 1
		first--
	}
	if *c.printed && (c.last < 0 || first > c.last+1) && c.separator != "" {
		if err := c.output(c.separator); err != nil {
			return err
		}
	}
	*c.printed = true
	for j, b := range splitSearchLines(c.data[start:offset], c.options.recordEnd) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := c.line(first+j, b, start); err != nil {
			return err
		}
		start += len(b) + 1
	}
	c.last = i
	return nil
}

func (o *textSearch) contextLines(data []byte, printed *bool, header string, output func(string) error) contextLines {
	if header != "" {
		header = strings.TrimSuffix(header, ":") + "-"
	}
	return contextLines{options: o, data: data, last: -1, printed: printed, header: header, separator: o.groupSeparator, numbers: o.flags['n'], offsets: o.flags['b'], output: output}
}
