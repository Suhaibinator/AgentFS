package shell

import (
	"fmt"
	"strconv"
	"strings"
)

// The shell's pipes are never terminals. Only explicit color requests
// produce ANSI sequences. Byte offsets share the column style.
type colorField int

const (
	pathStyle colorField = iota
	lineStyle
	columnStyle
	matchStyle
)

const resetStyle = "\x1b[0m"

type fieldStyle struct {
	fg, bg                   string
	bold, underline, intense bool
	code                     string
}

type searchPalette [4]fieldStyle

// Keep palette changes local to one command. Compile the escape sequences
// once, after applying all --colors overrides in argument order.
func (o *textSearch) colors() *searchPalette {
	if o.palette == nil {
		o.palette = &searchPalette{
			pathStyle:  {fg: "5"},
			lineStyle:  {fg: "2"},
			matchStyle: {fg: "1", bold: true},
		}
	}
	return o.palette
}

func (p *searchPalette) compile() {
	for i := range p {
		s := &p[i]
		if s.bold {
			s.code += "\x1b[1m"
		}
		if s.underline {
			s.code += "\x1b[4m"
		}
		for j, code := range [...]string{s.fg, s.bg} {
			if code == "" {
				continue
			}
			// Only named colors have a bright variant. Extended colors
			// already specify their exact palette index or RGB value.
			if s.intense && len(code) == 1 {
				code = "8;5;" + strconv.Itoa(8+int(code[0]-'0'))
			}
			s.code += "\x1b[" + strconv.Itoa(3+j) + code + "m"
		}
	}
}

func (o *textSearch) setColors(spec string) error {
	parts := strings.SplitN(spec, ":", 4)
	invalid := func() error {
		return fmt.Errorf("invalid color spec format: '%s'. Valid format is '(path|line|column|match):(fg|bg|style):(value)'.", spec)
	}
	if len(parts) < 2 || len(parts) > 3 {
		return invalid()
	}
	var field colorField
	switch strings.ToLower(parts[0]) {
	case "path":
		field = pathStyle
	case "line":
		field = lineStyle
	case "column":
		field = columnStyle
	case "match":
		field = matchStyle
	default:
		return fmt.Errorf("unrecognized output type '%s'. Choose from: path, line, column, match.", parts[0])
	}
	s := &o.colors()[field]
	attr := strings.ToLower(parts[1])
	switch attr {
	case "none":
		*s = fieldStyle{}
		return nil
	case "fg", "bg", "style":
		if len(parts) != 3 {
			return invalid()
		}
	default:
		return fmt.Errorf("unrecognized spec type '%s'. Choose from: fg, bg, style, none.", parts[1])
	}
	value := parts[2]
	if attr == "style" {
		style := strings.ToLower(value)
		switch style {
		case "bold", "nobold":
			s.bold = style == "bold"
		case "underline", "nounderline":
			s.underline = style == "underline"
		case "intense", "nointense":
			s.intense = style == "intense"
		default:
			return fmt.Errorf("unrecognized style attribute '%s'. Choose from: nobold, bold, nointense, intense, nounderline, underline.", value)
		}
		return nil
	}
	code, err := parseColor(value)
	if err != nil {
		return err
	}
	if attr == "fg" {
		s.fg = code
	} else {
		s.bg = code
	}
	return nil
}

// Build only validated SGR parameters. Never copy the supplied text into
// an escape sequence. A leading 3 for foreground or 4 for background is
// supplied when compiling the palette.
func parseColor(value string) (string, error) {
	name := strings.ToLower(value)
	for i, label := range [...]string{"black", "red", "green", "yellow", "blue", "magenta", "cyan", "white"} {
		if name == label {
			return strconv.Itoa(i), nil
		}
	}
	parts := strings.SplitN(value, ",", 4)
	for i, part := range parts {
		base := 10
		if hex, ok := strings.CutPrefix(part, "0x"); ok {
			part, base = hex, 16
		}
		n, err := strconv.ParseUint(strings.TrimPrefix(part, "+"), base, 8)
		if len(parts) == 1 {
			if err == nil {
				return "8;5;" + strconv.Itoa(int(n)), nil
			}
			if strings.Trim(value, "0123456789abcdefABCDEF") == "" {
				return "", fmt.Errorf("unrecognized ansi256 color number, should be '[0-255]' (or a hex number), but is '%s'", value)
			}
			return "", fmt.Errorf("unrecognized color name '%s'. Choose from: black, blue, green, red, cyan, magenta, yellow, white", value)
		}
		if err != nil || len(parts) != 3 {
			return "", fmt.Errorf("unrecognized RGB color triple, should be '[0-255],[0-255],[0-255]' (or a hex triple), but is '%s'", value)
		}
		parts[i] = strconv.Itoa(int(n))
	}
	return "8;2;" + strings.Join(parts, ";"), nil
}

func (o *textSearch) colorMatches() bool {
	return o.color && o.palette[matchStyle] != (fieldStyle{})
}

func (o *textSearch) style(field colorField, value string) string {
	if !o.color || value == "" {
		return value
	}
	code := o.palette[field].code
	// --stats counts the text written to the printer, excluding its
	// styling. Escape sequences present in the input still count.
	o.styleBytes += int64(2*len(resetStyle) + len(code))
	return resetStyle + code + value + resetStyle
}

func (o *textSearch) styleHeader(header, separator string) string {
	if header == "" {
		return ""
	}
	if strings.HasSuffix(header, "\x00") {
		separator = "\x00"
	}
	if !o.color && separator == header[len(header)-1:] {
		return header
	}
	return o.style(pathStyle, header[:len(header)-1]) + separator
}

// Highlight non-overlapping byte ranges without keeping a match list.
// Adjacent matches share one color run, even across capture boundaries.
type highlightedLine struct {
	options            *textSearch
	text               string
	out                strings.Builder
	start, end, hidden int
	indent             int
	truncated          bool
}

func (o *textSearch) highlight(text string, terminated bool) highlightedLine {
	return o.highlightLine(text, o.overWidth(text, terminated))
}

func (o *textSearch) highlightLine(text string, short bool) highlightedLine {
	original := len(text)
	text = o.trimmed(text)
	indent := original - len(text)
	if short {
		text = o.linePreview(text)
		if !o.colorMatches() {
			// An uncolored preview counts hidden matches by comparing
			// original match positions to the trimmed preview length.
			indent = 0
		}
	}
	return highlightedLine{options: o, text: text, truncated: short, indent: indent}
}

func (h *highlightedLine) add(start, end int) error {
	start, end = max(0, start-h.indent), max(0, end-h.indent)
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
