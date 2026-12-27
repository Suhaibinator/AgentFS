package shell

import (
	"context"
	"strconv"
	"strings"

	"github.com/rivo/uniseg"
)

// Column numbers and byte offsets are in bytes, even in UTF-8 mode.
// A whole-line result uses the offset of its line. -o uses the match.
func (o *textSearch) matchPrefix(header string, line, column, offset int) string {
	return o.linePrefix(header, line, column, offset, o.matchSeparator)
}

func (o *textSearch) linePrefix(header string, line, column, offset int, separator string) string {
	if !o.flags['n'] && !(o.column && column >= 0) && !o.flags['b'] {
		return o.styleHeader(header, separator)
	}
	fields := o.prefixFields(header, line, column, offset, separator)
	return strings.Join(fields[:], "")
}

// Ripgrep writes each field and separator separately. A block can end
// between any two of them, even in the middle of the prefix.
func (o *textSearch) prefixFields(header string, line, column, offset int, separator string) (fields [8]string) {
	if header != "" {
		fields[0], fields[1] = o.style(pathStyle, header[:len(header)-1]), separator
		if strings.HasSuffix(header, "\x00") {
			fields[1] = "\x00"
		}
	}
	if o.flags['n'] {
		fields[2], fields[3] = o.style(lineStyle, strconv.Itoa(line+1)), separator
	}
	if o.column && column >= 0 {
		fields[4], fields[5] = o.style(columnStyle, strconv.Itoa(column+1)), separator
	}
	if o.flags['b'] {
		fields[6], fields[7] = o.style(columnStyle, strconv.Itoa(offset)), separator
	}
	return fields
}

type searchLine struct {
	body, notice, end string
	terminated        bool
}

func (s *searchRun) writeLine(header string, line, column, offset int, separator string, record searchLine, output func(string) error) error {
	o := s.options
	if _, buffered := s.call.Stdout.(*bufferedUtilityOutput); !buffered || !s.ripgrep {
		return output(o.linePrefix(header, line, column, offset, separator) + record.body + record.notice + record.end)
	}
	for _, field := range o.prefixFields(header, line, column, offset, separator) {
		if field != "" {
			if err := output(field); err != nil {
				return err
			}
		}
	}
	// An existing terminator belongs to the original record. Ripgrep
	// writes a preview, its omission notice and a generated end separately.
	if record.terminated {
		return output(record.body + record.end)
	}
	for _, part := range [...]string{record.body, record.notice, record.end} {
		if part != "" {
			if err := output(part); err != nil {
				return err
			}
		}
	}
	return nil
}

// Inverted searches print matches on context lines. In multiline mode
// the matcher sees the record terminator even though the printer elides it.
func (s *searchRun) printLineMatches(ctx context.Context, text, header string, line, offset int, terminated, contextLine bool, output func(string) error) (bool, error) {
	o, pattern, ripgrep := s.options, s.patterns[0], s.ripgrep
	printed := false
	separator := o.matchSeparator
	if contextLine {
		separator = o.contextSeparator
	}
	includeEnd := !ripgrep || terminated
	original := text
	crlf := o.crlf && terminated && strings.HasSuffix(text, "\r")
	if crlf && !(contextLine && o.flags['U']) {
		text = text[:len(text)-1]
	}
	if contextLine && terminated && o.flags['U'] {
		text += o.recordEnd
		includeEnd = false
	}
	matches := pattern.matchOffsets(ctx, text, includeEnd)
	if o.template != nil {
		var err error
		text, matches, err = o.replaceMatches(ctx, pattern, text, o.flags['o'] || o.color || o.vimgrep || o.maxColumns > 0, includeEnd)
		if err != nil {
			return false, err
		}
	}
	if contextLine && terminated && o.flags['U'] {
		text = strings.TrimSuffix(text, o.recordEnd)
		if crlf {
			text = strings.TrimSuffix(text, "\r")
		}
		spans := matches
		matches = func(yield func(int, int) bool) {
			for start, end := range spans {
				if !yield(min(start, len(text)), min(end, len(text))) {
					return
				}
			}
		}
	}
	whole := o.trimmed(text)
	widthText := original
	if o.template != nil {
		widthText, terminated = text, false
	}
	truncated := o.overWidth(widthText, terminated)
	ending := o.lineEnd(terminated, crlf || o.flags['o'] || o.colorMatches() || o.template != nil || truncated)
	// A colored --vimgrep preview has one highlight (and its own count
	// of omitted matches) per result. A plain preview repeats all matches.
	perMatchPreview := truncated && o.preview && o.vimgrep && o.colorMatches()
	var repeatedStyle int64
	if !o.flags['o'] && (o.colorMatches() && !o.vimgrep || truncated && !perMatchPreview) {
		before := o.styleBytes
		h := o.highlightLine(text, truncated)
		column := -1
		for start, end := range matches {
			if column == -1 {
				column = start
			}
			if err := h.add(start, end); err != nil {
				return false, err
			}
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if contextLine && column < 0 {
			return false, nil
		}
		whole = h.body()
		if !o.vimgrep || column < 0 {
			return true, output(o.linePrefix(header, line, column, offset, separator) + whole + ending)
		}
		// The preview printer resets even an empty match style. Account
		// for those bytes on every line the printer actually emits.
		repeatedStyle = o.styleBytes - before
		o.styleBytes = before
	}
	for start, end := range matches {
		if start == end && !ripgrep {
			continue
		}
		body, pos := whole, offset
		if o.flags['o'] {
			body = o.matchBody(text[start:end], false)
			pos += start
		} else if perMatchPreview || o.colorMatches() && o.vimgrep && !truncated {
			h := o.highlightLine(text, truncated)
			if err := h.add(start, end); err != nil {
				return false, err
			}
			body = h.body()
		} else {
			o.styleBytes += repeatedStyle
		}
		printed = true
		if o.vimgrep && !o.flags['o'] {
			pos += start
		}
		var err error
		if o.colorMatches() {
			err = output(o.linePrefix(header, line, start, pos, separator) + body + ending)
		} else {
			record := searchLine{body: body, end: ending, terminated: terminated && !o.flags['o']}
			err = s.writeLine(header, line, start, pos, separator, record, output)
		}
		if err != nil {
			return printed, err
		}
		if !o.flags['o'] && !o.vimgrep {
			break
		}
	}
	if !printed && ripgrep && !contextLine && ctx.Err() == nil {
		return true, output(o.matchPrefix(header, line, -1, offset) + whole + ending)
	}
	return printed, ctx.Err()
}

// Emit headings only for files that actually produce output.
func (o *textSearch) headingOutput(write func(string) error, name string, previous *bool) func(string) error {
	first := true
	return func(value string) error {
		if first {
			first = false
			if *previous {
				// A parallel search separates per-file buffers with LF.
				// A single printer uses its configured record ending.
				separator := "\n"
				if o.singleThread {
					separator = o.outputEnd()
				}
				name = separator + name
			}
			*previous = true
			if err := write(name); err != nil {
				return err
			}
		}
		return write(value)
	}
}

// Trim only printed bytes. The matcher, columns and offsets continue to
// address the original text. A configured line delimiter stops trimming.
func (o *textSearch) trimmed(text string) string {
	if !o.trim {
		return text
	}
	if o.crlf {
		return strings.TrimLeft(text, " \t\v\f")
	}
	if o.recordEnd == "\x00" {
		return strings.TrimLeft(text, " \t\v\f\r\n")
	}
	return strings.TrimLeft(text, " \t\v\f\r")
}

// The color printer checks the byte limit before removing indentation.
func (o *textSearch) overWidth(text string, terminated bool) bool {
	if o.maxColumns == 0 {
		return false
	}
	if !o.colorMatches() {
		text = o.trimmed(text)
	}
	return o.tooLong(text, terminated)
}

// Ripgrep tests the byte length of the original record (including its
// terminator) but prints a preview in extended grapheme clusters. -o
// formats just the matched bytes, without the input terminator.
func (o *textSearch) tooLong(text string, terminated bool) bool {
	return o.maxColumns > 0 && (len(text) > o.maxColumns || terminated && len(text) == o.maxColumns)
}

func (o *textSearch) linePreview(text string) string {
	if !o.preview {
		return ""
	}
	rest, state := text, -1
	for i := 0; i < o.maxColumns && rest != ""; i++ {
		_, rest, _, state = uniseg.FirstGraphemeClusterInString(rest, state)
	}
	return text[:len(text)-len(rest)]
}

// A negative count indicates that this output mode does not collect match
// positions. Ripgrep uses different messages when positions are available.
func (o *textSearch) omission(preview string, contextLine bool, count int) string {
	if o.preview {
		if count < 0 {
			return preview + " [... omitted end of long line]"
		}
		if count == 1 {
			return preview + " [... 1 more match]"
		}
		return preview + " [... " + strconv.Itoa(count) + " more matches]"
	}
	if contextLine {
		return "[Omitted long context line]"
	}
	if count >= 0 {
		return "[Omitted long line with " + strconv.Itoa(count) + " matches]"
	}
	return "[Omitted long matching line]"
}

func (o *textSearch) plainLine(text string, terminated, contextLine bool) searchLine {
	text = o.trimmed(text)
	if !o.tooLong(text, terminated) {
		return searchLine{body: text, end: o.lineEnd(terminated, false), terminated: terminated}
	}
	if o.crlf && terminated {
		text = strings.TrimSuffix(text, "\r")
	}
	return searchLine{body: o.linePreview(text), notice: o.omission("", contextLine, -1), end: o.outputEnd()}
}

func (o *textSearch) matchBody(text string, multiline bool) string {
	text = o.trimmed(text)
	if o.preview && o.tooLong(text, false) {
		return o.omission(o.style(matchStyle, o.linePreview(text)), false, 0)
	}
	if o.tooLong(text, false) {
		return o.omission("", false, -1)
	}
	// The multiline printer resets each fragment even with match:none.
	if !multiline && !o.colorMatches() {
		return text
	}
	return o.style(matchStyle, text)
}
