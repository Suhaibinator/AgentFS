package shell

import "strings"

// The shell's pipes are never terminals. Only explicit color requests
// produce the ANSI sequences from ripgrep's default Linux palette.
const (
	resetStyle = "\x1b[0m"
	pathStyle  = "\x1b[35m"
	lineStyle  = "\x1b[32m"
	matchStyle = "\x1b[1m\x1b[31m"
)

func (o *textSearch) style(code, value string) string {
	if !o.color || value == "" {
		return value
	}
	// --stats counts the text written to the printer, excluding its
	// styling. Escape sequences present in the input still count.
	o.styleBytes += int64(2*len(resetStyle) + len(code))
	return resetStyle + code + value + resetStyle
}

func (o *textSearch) styleHeader(header string) string {
	if !o.color || header == "" {
		return header
	}
	return o.style(pathStyle, header[:len(header)-1]) + header[len(header)-1:]
}

// Highlight non-overlapping byte ranges without keeping a match list.
// Adjacent matches share one color run, even across capture boundaries.
type highlightedLine struct {
	options            *textSearch
	text               string
	out                strings.Builder
	start, end, hidden int
	truncated          bool
}

func (o *textSearch) highlight(text string, terminated bool) highlightedLine {
	short := o.tooLong(text, terminated)
	if short {
		text = o.linePreview(text)
	}
	return highlightedLine{options: o, text: text, truncated: short}
}

func (h *highlightedLine) add(start, end int) error {
	if start >= len(h.text) {
		h.hidden++
		return nil
	}
	end = min(end, len(h.text))
	if start == end {
		return nil
	}
	if start != h.end {
		h.flush()
		h.out.WriteString(h.text[h.end:start])
		h.start = start
	}
	h.end = end
	if h.out.Len() > defaultIntermediateBytes {
		return ErrIntermediateLimit
	}
	return nil
}

func (h *highlightedLine) flush() {
	if h.start < h.end {
		h.out.WriteString(h.options.style(matchStyle, h.text[h.start:h.end]))
	}
}

func (h *highlightedLine) body() string {
	h.flush()
	h.out.WriteString(h.text[h.end:])
	if h.truncated {
		return h.options.omission(h.out.String(), false, h.hidden)
	}
	return h.out.String()
}
