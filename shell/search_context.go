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
	highlight         func(string, bool) (string, error)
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
	prefix := c.options.styleHeader(c.header)
	if c.numbers {
		prefix += c.options.style(lineStyle, strconv.Itoa(i+1)) + "-"
	}
	if c.offsets {
		prefix += c.options.style(columnStyle, strconv.Itoa(offset)) + "-"
	}
	terminated := offset+len(b) < len(c.data)
	body := c.options.lineBody(string(b), terminated, true)
	if c.highlight != nil {
		var err error
		body, err = c.highlight(string(b), terminated)
		if err != nil {
			return err
		}
	}
	return c.output(prefix + body + c.options.recordEnd)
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

func (s *searchRun) contextLines(ctx context.Context, data []byte, header string, output func(string) error) contextLines {
	o := s.options
	if strings.HasSuffix(header, ":") {
		header = strings.TrimSuffix(header, ":") + "-"
	}
	c := contextLines{options: o, data: data, last: -1, printed: &s.printedGroup, header: header, separator: o.groupSeparator, numbers: o.flags['n'], offsets: o.flags['b'], output: output}
	if o.colorMatches() && o.flags['v'] {
		c.highlight = func(text string, terminated bool) (string, error) {
			h := o.highlight(text, terminated)
			for start, end := range s.patterns[0].matchOffsets(ctx, text, terminated) {
				if err := h.add(start, end); err != nil {
					return "", err
				}
			}
			return h.body(), ctx.Err()
		}
	}
	return c
}
