package gh

// Table and text helpers port the output formats of GitHub CLI's go-gh
// tableprinter and text packages (MIT License, Copyright (c) 2021 GitHub
// Inc., github.com/cli/go-gh v2.17.1, as used by cli/cli v2.106.1).

import (
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Table prints rows as gh does without a terminal: fields separated by
// tabs, one row per line, no header.
type Table struct {
	w   io.Writer
	col int
	err error
}

// NewTable returns a non-terminal table printer.
func NewTable(w io.Writer) *Table { return &Table{w: w} }

// AddHeader is accepted for parity with gh; headers are not printed
// without a terminal.
func (t *Table) AddHeader(...string) {}

// AddField adds a field to the current row. Newlines and tabs inside the
// field are kept, as gh keeps them.
func (t *Table) AddField(s string) {
	if t.col > 0 {
		t.write("\t")
	}
	t.write(s)
	t.col++
}

// AddTime adds a timestamp in RFC 3339, gh's non-terminal time format.
func (t *Table) AddTime(at time.Time) {
	if at.IsZero() {
		t.AddField("")
		return
	}
	t.AddField(at.Format(time.RFC3339))
}

// EndRow finishes the current row.
func (t *Table) EndRow() {
	t.write("\n")
	t.col = 0
}

// Render returns the first write error.
func (t *Table) Render() error { return t.err }

func (t *Table) write(s string) {
	if t.err == nil {
		_, t.err = io.WriteString(t.w, s)
	}
}

// RawFields prints gh's non-terminal "view" format: "key:\tvalue" lines,
// then "--" and the body (gh pr view, gh issue view).
type RawFields struct {
	w   io.Writer
	err error
}

// NewRawFields returns a view printer.
func NewRawFields(w io.Writer) *RawFields { return &RawFields{w: w} }

// Field prints "key:\tvalue".
func (r *RawFields) Field(key, value string) {
	if r.err == nil {
		_, r.err = fmt.Fprintf(r.w, "%s:\t%s\n", key, value)
	}
}

// Body prints "--" and the body.
func (r *RawFields) Body(body string) error {
	if r.err == nil {
		_, r.err = fmt.Fprintf(r.w, "--\n%s\n", body)
	}
	return r.err
}

// Err returns the first write error.
func (r *RawFields) Err() error { return r.err }

// alignedTable is go-gh's terminal table printer, which gh's --template
// tablerow/tablerender always use, at a fixed width.
type alignedTable struct {
	maxWidth int
	rows     [][]string
}

func (t *alignedTable) addRow(fields []string) { t.rows = append(t.rows, fields) }

func (t *alignedTable) render(w io.Writer) error {
	if len(t.rows) == 0 {
		return nil
	}
	defer func() { t.rows = nil }()
	const delim = "  "
	numCols := len(t.rows[0])
	widths := t.columnWidths(len(delim), numCols)
	// Write row by row so that a capped writer stops a large table before
	// all of it is rendered in memory.
	var b strings.Builder
	for _, row := range t.rows {
		b.Reset()
		for col, field := range row {
			if col > 0 {
				b.WriteString(delim)
			}
			width := 0
			if col < len(widths) {
				width = widths[col]
			}
			value := truncateDisplay(width, truncateMultiline(field))
			if col < numCols-1 {
				value = padRight(width, value)
			}
			b.WriteString(value)
		}
		if len(row) > 0 {
			b.WriteString("\n")
		}
		if _, err := io.WriteString(w, b.String()); err != nil {
			return err
		}
	}
	return nil
}

// columnWidths follows go-gh's ttyTablePrinter.calculateColumnWidths for
// fields that all truncate.
func (t *alignedTable) columnWidths(delimSize, numCols int) []int {
	maxColWidths := make([]int, numCols)
	colWidths := make([]int, numCols)
	for _, row := range t.rows {
		for col, field := range row {
			if col < numCols {
				maxColWidths[col] = max(maxColWidths[col], displayWidth(field))
			}
		}
	}
	availWidth := func() int {
		set := 0
		for _, w := range colWidths {
			set += w
		}
		return t.maxWidth - delimSize*(numCols-1) - set
	}
	numFixed := func() int {
		n := 0
		for _, w := range colWidths {
			if w > 0 {
				n++
			}
		}
		return n
	}
	if w := availWidth(); w > 0 {
		if flex := numCols - numFixed(); flex > 0 {
			per := w / flex
			for col := range numCols {
				if m := maxColWidths[col]; m < per {
					colWidths[col] = m
				}
			}
		}
	}
	if flex := numCols - numFixed(); flex > 0 {
		per := availWidth() / flex
		for col := range numCols {
			if colWidths[col] == 0 {
				if m := maxColWidths[col]; m < per {
					colWidths[col] = m
				} else if per > 0 {
					colWidths[col] = per
				}
			}
		}
	}
	if w := availWidth(); w > 0 {
		for col := range numCols {
			add := min(w, maxColWidths[col]-colWidths[col])
			colWidths[col] += add
			w -= add
			if w <= 0 {
				break
			}
		}
	}
	return colWidths
}

func truncateMultiline(s string) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		return s[:i] + "..."
	}
	return s
}

// displayWidth approximates terminal cell width: wide East Asian
// characters count two cells, combining marks and controls none.
// A multi-line string is as wide as its widest line.
func displayWidth(s string) int {
	widest, w := 0, 0
	for _, r := range s {
		if r == '\n' {
			widest, w = max(widest, w), 0
			continue
		}
		w += runeWidth(r)
	}
	return max(widest, w)
}

func runeWidth(r rune) int {
	switch {
	case r == utf8.RuneError || unicode.Is(unicode.Mn, r) || unicode.IsControl(r) || r == 0x200B:
		return 0
	case r >= 0x1100 && (r <= 0x115F || r == 0x2329 || r == 0x232A ||
		(r >= 0x2E80 && r <= 0xA4CF && r != 0x303F) || (r >= 0xAC00 && r <= 0xD7A3) ||
		(r >= 0xF900 && r <= 0xFAFF) || (r >= 0xFE30 && r <= 0xFE4F) || (r >= 0xFF00 && r <= 0xFF60) ||
		(r >= 0xFFE0 && r <= 0xFFE6) || (r >= 0x1F300 && r <= 0x1F64F) || (r >= 0x1F900 && r <= 0x1F9FF) ||
		(r >= 0x20000 && r <= 0x3FFFD)):
		return 2
	}
	return 1
}

// truncateDisplay is go-gh's text.Truncate: cut to maxWidth cells, ending
// in "..." when there is room for it.
func truncateDisplay(maxWidth int, s string) string {
	if displayWidth(s) <= maxWidth {
		return s
	}
	tail := ""
	if maxWidth >= 5 {
		tail = "..."
	}
	limit := maxWidth - len(tail)
	var b strings.Builder
	w := 0
	for _, r := range s {
		rw := runeWidth(r)
		if w+rw > limit {
			break
		}
		b.WriteRune(r)
		w += rw
	}
	b.WriteString(tail)
	out := b.String()
	if displayWidth(out) < maxWidth {
		out += " "
	}
	return out
}

func padRight(width int, s string) string {
	if pad := width - displayWidth(s); pad > 0 {
		return s + strings.Repeat(" ", pad)
	}
	return s
}

// Pluralize returns "1 thing" or "N things".
func Pluralize(n int, thing string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, thing)
	}
	return fmt.Sprintf("%d %ss", n, thing)
}
