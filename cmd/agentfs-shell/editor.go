package main

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// editor is a line editor's state, without any I/O: keys go in through in
// and step, and redraw returns the bytes that show the line on a terminal.
// The buffer may hold several lines, as a multi-line command recalled from
// history does; lines after the first show the continuation prompt.
type editor struct {
	prompt  string
	buf     []rune
	pos     int      // cursor, an index into buf
	history *history // may be nil
	histPos int      // the history entry shown; len(entries) is the new line
	edits   map[int][]rune
	killed  []rune // text for Ctrl-Y
	in      []byte // input not handled yet

	cursorRow int  // the cursor's row on the terminal, from the prompt's row
	clear     bool // clear the screen at the next redraw
}

// continuationPrompt starts the second and later lines of a buffer.
const continuationPrompt = "> "

type editResult int

const (
	editMore      editResult = iota // the input ran out
	editAccept                      // Enter
	editInterrupt                   // Ctrl-C
	editEOF                         // Ctrl-D on an empty line
	editSuspend                     // Ctrl-Z
)

type keyOp int

const (
	opIgnore keyOp = iota
	opInsert
	opAccept
	opInterrupt
	opCtrlD
	opSuspend
	opLeft
	opRight
	opWordLeft
	opWordRight
	opHome
	opEnd
	opBackspace
	opDelete
	opKillEnd
	opKillStart
	opKillSpaceWord // Ctrl-W: back to whitespace
	opKillWordBack  // Alt-Backspace: back to the start of a word
	opKillWordFwd   // Alt-D
	opYank
	opTranspose
	opUp
	opDown
	opHistPrev
	opHistNext
	opClear
)

type key struct {
	op keyOp
	r  rune // for opInsert
}

var controlKeys = [...]keyOp{
	0x01: opHome,      // Ctrl-A
	0x02: opLeft,      // Ctrl-B
	0x03: opInterrupt, // Ctrl-C
	0x04: opCtrlD,
	0x05: opEnd,       // Ctrl-E
	0x06: opRight,     // Ctrl-F
	0x08: opBackspace, // Ctrl-H
	0x0a: opAccept,    // Ctrl-J
	0x0b: opKillEnd,   // Ctrl-K
	0x0c: opClear,     // Ctrl-L
	0x0d: opAccept,    // Enter
	0x0e: opHistNext,  // Ctrl-N
	0x10: opHistPrev,  // Ctrl-P
	0x14: opTranspose, // Ctrl-T
	0x15: opKillStart, // Ctrl-U
	0x17: opKillSpaceWord,
	0x19: opYank, // Ctrl-Y
	0x1a: opSuspend,
	0x1f: opIgnore,
}

// parseKey decodes the key at the start of b and returns it with the number
// of bytes it takes. It returns 0 bytes when b holds only the start of a
// key, such as part of an escape sequence or of a UTF-8 character.
func parseKey(b []byte) (key, int) {
	if len(b) == 0 {
		return key{}, 0
	}
	c := b[0]
	switch {
	case c == 0x1b:
		return parseEscape(b)
	case c == 0x7f:
		return key{op: opBackspace}, 1
	case c == '\t':
		return key{op: opInsert, r: '\t'}, 1
	case c == '\r' && len(b) > 1 && b[1] == '\n':
		return key{op: opAccept}, 2
	case int(c) < len(controlKeys):
		return key{op: controlKeys[c]}, 1
	case c < 0x20:
		return key{}, 1
	case c < utf8.RuneSelf:
		return key{op: opInsert, r: rune(c)}, 1
	case !utf8.FullRune(b):
		return key{}, 0
	}
	r, n := utf8.DecodeRune(b)
	if r == utf8.RuneError {
		return key{}, n // an invalid byte
	}
	return key{op: opInsert, r: r}, n
}

// parseEscape decodes a key that starts with ESC: a CSI or SS3 sequence such
// as an arrow key, or Alt with another key.
func parseEscape(b []byte) (key, int) {
	if len(b) < 2 {
		return key{}, 0
	}
	switch b[1] {
	case '[':
		// CSI: parameter bytes, intermediate bytes, then a final byte.
		i := 2
		for i < len(b) && b[i] >= 0x20 && b[i] <= 0x3f {
			i++
		}
		if i == len(b) {
			return key{}, 0
		}
		if b[i] < 0x40 || b[i] > 0x7e {
			return key{}, i // malformed: drop it
		}
		return key{op: csiKey(string(b[2:i]), b[i])}, i + 1
	case 'O':
		if len(b) < 3 {
			return key{}, 0
		}
		return key{op: csiKey("", b[2])}, 3
	case 'b', 'B':
		return key{op: opWordLeft}, 2
	case 'f', 'F':
		return key{op: opWordRight}, 2
	case 'd', 'D':
		return key{op: opKillWordFwd}, 2
	case 0x7f, 0x08:
		return key{op: opKillWordBack}, 2
	case 0x1b:
		return key{}, 1 // ESC ESC: drop the first
	}
	// Alt with any other key does nothing.
	_, n := parseKey(b[1:])
	if n == 0 {
		return key{}, 0
	}
	return key{}, 1 + n
}

// csiKey names the key that a CSI or SS3 sequence with params and final
// byte final sends.
func csiKey(params string, final byte) keyOp {
	modifier := ""
	if _, m, ok := strings.Cut(params, ";"); ok {
		modifier = m
	}
	word := modifier == "3" || modifier == "5" || modifier == "9" // Alt, Ctrl, Meta
	switch final {
	case 'A':
		return opUp
	case 'B':
		return opDown
	case 'C':
		if word {
			return opWordRight
		}
		return opRight
	case 'D':
		if word {
			return opWordLeft
		}
		return opLeft
	case 'H':
		return opHome
	case 'F':
		return opEnd
	case '~':
		n, _, _ := strings.Cut(params, ";")
		switch n {
		case "1", "7":
			return opHome
		case "4", "8":
			return opEnd
		case "3":
			if word {
				return opKillWordFwd
			}
			return opDelete
		}
	}
	return opIgnore
}

// start begins a new line with prompt. Input already received stays.
func (e *editor) start(prompt string) {
	e.prompt, e.buf, e.pos, e.edits, e.cursorRow, e.clear = prompt, nil, 0, nil, 0, false
	e.histPos = e.historyLen()
}

func (e *editor) historyLen() int {
	if e.history == nil {
		return 0
	}
	return len(e.history.entries)
}

// line returns the buffer.
func (e *editor) line() string { return string(e.buf) }

// step handles the keys in e.in until one ends the line or the input runs
// out. Input after the key that ends the line stays in e.in.
func (e *editor) step() editResult {
	for {
		k, n := parseKey(e.in)
		if n == 0 {
			return editMore
		}
		e.in = e.in[n:]
		if res := e.handle(k); res != editMore {
			return res
		}
	}
}

func (e *editor) handle(k key) editResult {
	switch k.op {
	case opInsert:
		e.insert([]rune{k.r})
	case opAccept:
		return editAccept
	case opInterrupt:
		return editInterrupt
	case opSuspend:
		return editSuspend
	case opCtrlD:
		if len(e.buf) == 0 {
			return editEOF
		}
		e.deleteRange(e.pos, e.nextPos(e.pos))
	case opLeft:
		e.pos = e.prevPos(e.pos)
	case opRight:
		e.pos = e.nextPos(e.pos)
	case opWordLeft:
		e.pos = e.wordStart(e.pos, isWordRune)
	case opWordRight:
		e.pos = e.wordEnd(e.pos)
	case opHome:
		e.pos = e.lineStart(e.pos)
	case opEnd:
		e.pos = e.lineEnd(e.pos)
	case opBackspace:
		e.deleteRange(e.prevPos(e.pos), e.pos)
	case opDelete:
		e.deleteRange(e.pos, e.nextPos(e.pos))
	case opKillEnd:
		e.kill(e.pos, e.lineEnd(e.pos))
	case opKillStart:
		e.kill(e.lineStart(e.pos), e.pos)
	case opKillSpaceWord:
		e.kill(e.wordStart(e.pos, func(r rune) bool { return !unicode.IsSpace(r) }), e.pos)
	case opKillWordBack:
		e.kill(e.wordStart(e.pos, isWordRune), e.pos)
	case opKillWordFwd:
		e.kill(e.pos, e.wordEnd(e.pos))
	case opYank:
		e.insert(e.killed)
	case opTranspose:
		e.transpose()
	case opUp:
		if start := e.lineStart(e.pos); start > 0 {
			e.pos = e.column(e.lineStart(start-1), e.pos-start)
		} else {
			e.recall(e.histPos - 1)
		}
	case opDown:
		if end := e.lineEnd(e.pos); end < len(e.buf) {
			e.pos = e.column(end+1, e.pos-e.lineStart(e.pos))
		} else {
			e.recall(e.histPos + 1)
		}
	case opHistPrev:
		e.recall(e.histPos - 1)
	case opHistNext:
		e.recall(e.histPos + 1)
	case opClear:
		e.clear = true
	}
	return editMore
}

func (e *editor) insert(rs []rune) {
	e.buf = slices.Insert(e.buf, e.pos, rs...)
	e.pos += len(rs)
}

func (e *editor) deleteRange(from, to int) {
	e.buf = slices.Delete(e.buf, from, to)
	e.pos = from
}

func (e *editor) kill(from, to int) {
	if from < to {
		e.killed = slices.Clone(e.buf[from:to])
		e.deleteRange(from, to)
	}
}

// transpose swaps the characters before and at the cursor, or the last two
// at the end of a line, and moves past them, as Ctrl-T does in readline.
func (e *editor) transpose() {
	p := e.pos
	if p == len(e.buf) || e.buf[p] == '\n' {
		p--
	}
	if p < 1 || e.buf[p] == '\n' || e.buf[p-1] == '\n' {
		return
	}
	e.buf[p-1], e.buf[p] = e.buf[p], e.buf[p-1]
	e.pos = p + 1
}

// prevPos and nextPos step over a character with the zero-width
// characters, such as combining accents, that follow it.
func (e *editor) prevPos(p int) int {
	if p > 0 {
		p--
	}
	for p > 0 && runeWidth(e.buf[p]) == 0 && e.buf[p] != '\n' {
		p--
	}
	return p
}

func (e *editor) nextPos(p int) int {
	if p < len(e.buf) {
		p++
	}
	for p < len(e.buf) && runeWidth(e.buf[p]) == 0 && e.buf[p] != '\n' {
		p++
	}
	return p
}

func (e *editor) lineStart(p int) int {
	for p > 0 && e.buf[p-1] != '\n' {
		p--
	}
	return p
}

func (e *editor) lineEnd(p int) int {
	for p < len(e.buf) && e.buf[p] != '\n' {
		p++
	}
	return p
}

// column returns the position col characters into the line that starts at
// start, or the line's end.
func (e *editor) column(start, col int) int {
	return min(start+col, e.lineEnd(start))
}

func isWordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

// wordStart returns the start of the word before p, skipping the
// non-word characters before it first.
func (e *editor) wordStart(p int, word func(rune) bool) int {
	for p > 0 && !word(e.buf[p-1]) {
		p--
	}
	for p > 0 && word(e.buf[p-1]) {
		p--
	}
	return p
}

// wordEnd returns the end of the word at or after p.
func (e *editor) wordEnd(p int) int {
	for p < len(e.buf) && !isWordRune(e.buf[p]) {
		p++
	}
	for p < len(e.buf) && isWordRune(e.buf[p]) {
		p++
	}
	return p
}

// recall shows history entry i, or the new line at the end of history,
// keeping edits to the entry it leaves until the line ends. Going back puts
// the cursor at the end of the entry's first line and going forward at its
// end, so the next Up or Down moves to the next entry.
func (e *editor) recall(i int) {
	if i < 0 || i > e.historyLen() || i == e.histPos {
		return
	}
	if e.edits == nil {
		e.edits = map[int][]rune{}
	}
	e.edits[e.histPos] = e.buf
	back := i < e.histPos
	e.histPos = i
	if edited, ok := e.edits[i]; ok {
		e.buf = edited
	} else {
		e.buf = []rune(e.history.entries[i])
	}
	e.pos = len(e.buf)
	if back {
		e.pos = e.lineEnd(0)
	}
}

// redraw returns the bytes that draw the prompt and buffer over the ones
// drawn before, on a terminal width columns wide, and leave the cursor at
// e.pos. It relies on deferred wrapping, as xterm and its successors do:
// after a terminal writes in its last column, the cursor stays there until
// the next character.
func (e *editor) redraw(width int) []byte {
	var out []byte
	if e.clear {
		out = append(out, "\x1b[H\x1b[2J"...)
		e.clear = false
	} else if e.cursorRow > 0 {
		out = fmt.Appendf(out, "\x1b[%dA", e.cursorRow)
	}
	out = append(out, "\r\x1b[J"...)
	lay := layout{width: max(width, 2), out: out}
	lay.text([]rune(e.prompt))
	curRow, curCol := -1, 0
	for i, r := range e.buf {
		if r == '\n' {
			if i == e.pos {
				curRow, curCol = lay.row, min(lay.col, lay.width-1)
			}
			lay.out = append(lay.out, "\r\n"...)
			lay.row, lay.col = lay.row+1, 0
			lay.text([]rune(continuationPrompt))
			continue
		}
		s, w := glyph(r)
		lay.wrap(w)
		if i == e.pos {
			curRow, curCol = lay.row, lay.col
		}
		lay.put(s, w)
	}
	if lay.col == lay.width {
		// Move to the next row now, for the cursor to show there.
		lay.out = append(lay.out, "\r\n"...)
		lay.row, lay.col = lay.row+1, 0
	}
	if curRow < 0 {
		curRow, curCol = lay.row, lay.col
	}
	out = lay.out
	if up := lay.row - curRow; up > 0 {
		out = fmt.Appendf(out, "\x1b[%dA", up)
	}
	out = append(out, '\r')
	if curCol > 0 {
		out = fmt.Appendf(out, "\x1b[%dC", curCol)
	}
	e.cursorRow = curRow
	return out
}

// finish returns the bytes that redraw the line with the cursor at its end
// and then write suffix, which leaves the line on the screen.
func (e *editor) finish(width int, suffix string) []byte {
	e.pos = len(e.buf)
	out := append(e.redraw(width), suffix...)
	e.cursorRow = 0
	return out
}

// newRow returns the bytes that move the cursor to the start of a new row
// unless it is already at the start of an empty one, as zsh does before a
// prompt: after output that did not end in a newline, the spaces fill the
// row and wrap to the next one.
func newRow(width int) string {
	return strings.Repeat(" ", max(width, 2)) + "\r\x1b[K"
}

// layout tracks where text written to a terminal goes.
type layout struct {
	width, row, col int
	out             []byte
}

// wrap moves to the next row unless a character w columns wide fits on
// this one. A wide character in the last column wraps on its own.
func (l *layout) wrap(w int) {
	if l.col+w <= l.width {
		return
	}
	if l.col < l.width {
		l.out = append(l.out, strings.Repeat(" ", l.width-l.col)...)
	}
	l.row, l.col = l.row+1, 0
}

func (l *layout) put(s string, w int) {
	l.out = append(l.out, s...)
	l.col += w
}

func (l *layout) text(rs []rune) {
	for _, r := range rs {
		s, w := glyph(r)
		l.wrap(w)
		l.put(s, w)
	}
}

// glyph returns how r shows on the terminal and how many columns it takes.
// Control characters show as ^X.
func glyph(r rune) (string, int) {
	switch {
	case r < 0x20 || r == 0x7f:
		return "^" + string(r^0x40), 2
	case r >= 0x80 && r < 0xa0:
		return "�", 1
	}
	return string(r), runeWidth(r)
}

// runeWidth returns the number of columns r takes on a terminal: 0 for
// combining and format characters, 2 for East Asian wide characters and
// most emoji, and 1 for the rest. Terminals disagree about some emoji.
func runeWidth(r rune) int {
	switch {
	case r == 0xad:
		return 1
	case r >= 0x1160 && r <= 0x11ff, unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf):
		return 0
	case r < 0x1100:
		return 1
	}
	_, wide := slices.BinarySearchFunc(wideRanges, r, func(rg [2]rune, r rune) int {
		switch {
		case rg[1] < r:
			return -1
		case rg[0] > r:
			return 1
		}
		return 0
	})
	if wide {
		return 2
	}
	return 1
}

// wideRanges are the East Asian Wide and Fullwidth ranges of Unicode, with
// the emoji that terminals show two columns wide, in order.
var wideRanges = [][2]rune{
	{0x1100, 0x115f}, {0x231a, 0x231b}, {0x2329, 0x232a}, {0x23e9, 0x23ec},
	{0x23f0, 0x23f0}, {0x23f3, 0x23f3}, {0x25fd, 0x25fe}, {0x2614, 0x2615},
	{0x2648, 0x2653}, {0x267f, 0x267f}, {0x2693, 0x2693}, {0x26a1, 0x26a1},
	{0x26aa, 0x26ab}, {0x26bd, 0x26be}, {0x26c4, 0x26c5}, {0x26ce, 0x26ce},
	{0x26d4, 0x26d4}, {0x26ea, 0x26ea}, {0x26f2, 0x26f3}, {0x26f5, 0x26f5},
	{0x26fa, 0x26fa}, {0x26fd, 0x26fd}, {0x2705, 0x2705}, {0x270a, 0x270b},
	{0x2728, 0x2728}, {0x274c, 0x274c}, {0x274e, 0x274e}, {0x2753, 0x2755},
	{0x2757, 0x2757}, {0x2795, 0x2797}, {0x27b0, 0x27b0}, {0x27bf, 0x27bf},
	{0x2b1b, 0x2b1c}, {0x2b50, 0x2b50}, {0x2b55, 0x2b55}, {0x2e80, 0x303e},
	{0x3041, 0x33ff}, {0x3400, 0x4dbf}, {0x4e00, 0x9fff}, {0xa000, 0xa4cf},
	{0xa960, 0xa97f}, {0xac00, 0xd7a3}, {0xf900, 0xfaff}, {0xfe10, 0xfe19},
	{0xfe30, 0xfe6f}, {0xff00, 0xff60}, {0xffe0, 0xffe6}, {0x16fe0, 0x16fe4},
	{0x17000, 0x18cff}, {0x1b000, 0x1b2ff}, {0x1f004, 0x1f004}, {0x1f0cf, 0x1f0cf},
	{0x1f18e, 0x1f18e}, {0x1f191, 0x1f19a}, {0x1f200, 0x1f202}, {0x1f210, 0x1f23b},
	{0x1f240, 0x1f248}, {0x1f250, 0x1f251}, {0x1f260, 0x1f265}, {0x1f300, 0x1f320},
	{0x1f32d, 0x1f335}, {0x1f337, 0x1f37c}, {0x1f37e, 0x1f393}, {0x1f3a0, 0x1f3ca},
	{0x1f3cf, 0x1f3d3}, {0x1f3e0, 0x1f3f0}, {0x1f3f4, 0x1f3f4}, {0x1f3f8, 0x1f43e},
	{0x1f440, 0x1f440}, {0x1f442, 0x1f4fc}, {0x1f4ff, 0x1f53d}, {0x1f54b, 0x1f54e},
	{0x1f550, 0x1f567}, {0x1f57a, 0x1f57a}, {0x1f595, 0x1f596}, {0x1f5a4, 0x1f5a4},
	{0x1f5fb, 0x1f64f}, {0x1f680, 0x1f6c5}, {0x1f6cc, 0x1f6cc}, {0x1f6d0, 0x1f6d2},
	{0x1f6d5, 0x1f6d7}, {0x1f6dc, 0x1f6df}, {0x1f6eb, 0x1f6ec}, {0x1f6f4, 0x1f6fc},
	{0x1f7e0, 0x1f7eb}, {0x1f7f0, 0x1f7f0}, {0x1f90c, 0x1f93a}, {0x1f93c, 0x1f945},
	{0x1f947, 0x1f9ff}, {0x1fa70, 0x1faff}, {0x20000, 0x2fffd}, {0x30000, 0x3fffd},
}
