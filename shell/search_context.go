package shell

import (
	"bytes"
	"context"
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
	prefix := c.options.linePrefix(c.header, i, -1, offset, c.options.contextSeparator)
	body, end := c.options.lineBody(string(b), terminated, true)
	return c.output(prefix + body + end)
}

// With -m1 GNU grep can use its own output as input. After a terminated
// match, a subsequent read for context can see blocks just written. Leave
// the shared stdin position at the match, as with ordinary -m searches.
func (c *contextLines) follow(ctx context.Context, file *redirectFile, base, offset int) error {
	for c.after > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(file.data) > base+len(c.data) {
			c.data = file.data[base:]
		}
		if offset >= len(c.data) {
			break
		}
		line, _, terminated := bytes.Cut(c.data[offset:], []byte(c.options.recordEnd))
		if err := c.line(c.last+1, line, offset); err != nil {
			return err
		}
		if !terminated {
			break // EOF was already observed before printing this record.
		}
		c.after--
		offset += len(line) + 1
	}
	return nil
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
	c := contextLines{options: o, data: data, last: -1, printed: &s.printedGroup, header: header, separator: o.groupSeparator, output: output}
	if !s.ripgrep && o.flags['o'] {
		// GNU grep still groups matches with -o. Context contributes
		// only its matching substrings, which can occur with -v.
		c.matches = func(i, offset int, text string, terminated bool) (bool, error) {
			if !o.flags['v'] || len(s.patterns) == 0 {
				return true, nil
			}
			_, err := o.printLineMatches(ctx, s.patterns[0], text, header, i, offset, false, terminated, true, output)
			return true, err
		}
	}
	if s.ripgrep && o.flags['v'] && (o.colorMatches() || o.column || o.vimgrep || o.flags['o'] || o.template != nil) {
		c.matches = func(i, offset int, text string, terminated bool) (bool, error) {
			return o.printLineMatches(ctx, s.patterns[0], text, header, i, offset, true, terminated, true, output)
		}
	}
	return c
}
