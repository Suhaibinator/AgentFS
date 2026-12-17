package shell

import (
	"bytes"
	"context"
	"strings"
)

// contextLines walks back only through the unprinted part of this input.
// A huge -B value never causes a proportional allocation. The group marker
// spans inputs, but the cursor and pending after-context belong to one file.
type contextLines struct {
	matches           func(int, int, string, bool) (bool, error)
	json              *jsonReport
	options           *textSearch
	data              []byte
	last, after       int
	printed           *bool
	header, separator string
	output            func(string) error
}

func (c *contextLines) line(i int, b []byte, offset int) error {
	c.last = i
	if c.json != nil {
		return c.json.record("context", i, offset, offset+len(b)+1, c.json.run.multiline)
	}
	terminated := offset+len(b) < len(c.data)
	if c.matches != nil {
		if printed, err := c.matches(i, offset, string(b), terminated); printed || err != nil {
			return err
		}
	}
	prefix := c.options.linePrefix(c.header, i, -1, offset, "-")
	body := c.options.lineBody(string(b), terminated, true)
	return c.output(prefix + body + c.options.lineEnd(terminated, c.options.tooLong(string(b), terminated)))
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
	c := contextLines{options: o, data: data, last: -1, printed: &s.printedGroup, header: header, separator: o.groupSeparator, output: output}
	if s.ripgrep && o.flags['v'] && (o.colorMatches() || o.column || o.vimgrep || o.flags['o'] || o.template != nil) {
		c.matches = func(i, offset int, text string, terminated bool) (bool, error) {
			return o.printLineMatches(ctx, s.patterns[0], text, header, i, offset, true, terminated, "-", output)
		}
	}
	return c
}
