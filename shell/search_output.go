package shell

import (
	"context"
	"strconv"

	"github.com/rivo/uniseg"
)

// Column numbers and byte offsets are in bytes, even in UTF-8 mode.
// A whole-line result uses the offset of its line. -o uses the match.
func (o *textSearch) matchPrefix(header string, line, column, offset int) string {
	header = o.styleHeader(header)
	if o.flags['n'] {
		header += o.style(lineStyle, strconv.Itoa(line+1)) + ":"
	}
	if o.column && column >= 0 {
		header += o.style(columnStyle, strconv.Itoa(column+1)) + ":"
	}
	if o.flags['b'] {
		header += o.style(columnStyle, strconv.Itoa(offset)) + ":"
	}
	return header
}

func (o *textSearch) printMatches(ctx context.Context, pattern *lineRegexp, text, header string, line, offset int, ripgrep, terminated bool, output func(string) error) (bool, error) {
	printed := false
	matches := pattern.matchOffsets(ctx, text, !ripgrep || terminated)
	if o.template != nil {
		var err error
		text, matches, err = o.replaceMatches(ctx, pattern, text, o.flags['o'] || o.color || o.vimgrep || o.maxColumns > 0, terminated)
		if err != nil {
			return false, err
		}
	}
	whole := text
	truncated := o.tooLong(text, terminated)
	// A colored --vimgrep preview has one highlight (and its own count
	// of omitted matches) per result. A plain preview repeats all matches.
	perMatchPreview := truncated && o.preview && o.vimgrep && o.colorMatches()
	var repeatedStyle int64
	if !o.flags['o'] && (o.colorMatches() && !o.vimgrep || truncated && !perMatchPreview) {
		before := o.styleBytes
		h := o.highlight(text, terminated)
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
		whole = h.body()
		if !o.vimgrep || column < 0 {
			return true, output(o.matchPrefix(header, line, column, offset) + whole + o.recordEnd)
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
		} else if perMatchPreview {
			h := o.highlight(text, terminated)
			if err := h.add(start, end); err != nil {
				return printed, err
			}
			body = h.body()
		} else if o.colorMatches() && o.vimgrep && !truncated {
			body = text[:start] + o.style(matchStyle, text[start:end]) + text[end:]
		} else {
			o.styleBytes += repeatedStyle
		}
		printed = true
		if err := output(o.matchPrefix(header, line, start, pos) + body + o.recordEnd); err != nil {
			return printed, err
		}
		if !o.flags['o'] && !o.vimgrep {
			break
		}
	}
	if !printed && ripgrep && ctx.Err() == nil {
		return true, output(o.matchPrefix(header, line, -1, offset) + whole + o.recordEnd)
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

func (o *textSearch) lineBody(text string, terminated, contextLine bool) string {
	if !o.tooLong(text, terminated) {
		return text
	}
	return o.omission(o.linePreview(text), contextLine, -1)
}

func (o *textSearch) matchBody(text string, multiline bool) string {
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
