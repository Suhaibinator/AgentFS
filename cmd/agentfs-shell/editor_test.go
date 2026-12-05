package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	left, right, up, down = "\x1b[D", "\x1b[C", "\x1b[A", "\x1b[B"
	backspace             = "\x7f"
)

// typeKeys feeds input to e and returns the result of the last step.
func typeKeys(e *editor, input string) editResult {
	e.in = append(e.in, input...)
	return e.step()
}

func wantLine(t *testing.T, e *editor, line string, pos int) {
	t.Helper()
	if e.line() != line || e.pos != pos {
		t.Fatalf("line %q, cursor %d; want %q, cursor %d", e.line(), e.pos, line, pos)
	}
}

func TestEditorKeys(t *testing.T) {
	for _, c := range []struct {
		name, input, line string
		pos               int
	}{
		{"insert in the middle", "echo helo" + left + left + "l", "echo hello", 8},
		{"right", "abc" + left + left + right + "X", "abXc", 3},
		{"ctrl-b and ctrl-f", "abc\x02\x02\x06X", "abXc", 3},
		{"ss3 arrows", "abc\x1bOD\x1bODX", "aXbc", 2},
		{"home and end", "bc\x1b[Ha\x1b[Fd", "abcd", 4},
		{"home and end as ~", "bc\x1b[1~a\x1b[4~d\x1b[7~\x1b[8~", "abcd", 4},
		{"ss3 home", "bc\x1bOHa", "abc", 1},
		{"ctrl-a and ctrl-e", "bc\x01a\x05d", "abcd", 4},
		{"backspace", "abcd" + backspace + "\x08", "ab", 2},
		{"backspace at start", "ab\x01" + backspace, "ab", 0},
		{"delete", "abcd\x01\x1b[3~", "bcd", 0},
		{"ctrl-d deletes mid-line", "abcd" + left + left + "\x04", "abd", 2},
		{"ctrl-d at the end", "ab\x04", "ab", 2},
		{"ctrl-u", "abc def" + left + left + "\x15", "ef", 0},
		{"ctrl-k", "abc def" + left + left + "\x0b", "abc d", 5},
		{"ctrl-w", "ls -l /a/b  \x17", "ls -l ", 6},
		{"ctrl-w then ctrl-y", "a bc\x17\x19\x19", "a bcbc", 6},
		{"ctrl-k then ctrl-y", "abc\x01\x0b\x19\x19", "abcabc", 6},
		{"alt-b and alt-f", "foo bar.baz\x1bb\x1bbX\x1bfY", "foo XbarY.baz", 9},
		{"ctrl-left and ctrl-right", "foo bar\x1b[1;5D\x1b[1;5DX\x1b[1;5CY", "XfooY bar", 5},
		{"alt-left", "foo bar\x1b[1;3DX", "foo Xbar", 5},
		{"alt-backspace", "a/b-cd\x1b\x7f", "a/b-", 4},
		{"alt-d", "ab cd ef\x01\x1bf\x1bd", "ab ef", 2},
		{"ctrl-t", "ab\x14", "ba", 2},
		{"ctrl-t mid-line", "abc\x01\x06\x14", "bac", 2},
		{"tab is inserted", "a\tb", "a\tb", 3},
		{"utf-8", "héllo wörld" + left + "ö", "héllo wörlöd", 11},
		{"cjk", "日本" + left + "語", "日語本", 2},
		{"combining accent moves as one", "éx" + left + left + "a", "aéx", 1},
		{"backspace deletes a combining accent with its letter", "aé" + backspace, "a", 1},
		{"unknown sequences are ignored", "a\x1b[200~\x1b[1;2P\x1b[99~\x1bxb", "ab", 2},
		{"bad utf-8 is dropped", "a\xffb", "ab", 2},
		{"other control keys are ignored", "a\x00\x07\x1d\x1eb", "ab", 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			var e editor
			e.start("$ ")
			if res := typeKeys(&e, c.input); res != editMore {
				t.Fatalf("result %d", res)
			}
			wantLine(t, &e, c.line, c.pos)
		})
	}
}

func TestEditorEndsLines(t *testing.T) {
	var e editor
	e.start("$ ")
	if res := typeKeys(&e, "echo a\recho b\r\nrest"); res != editAccept || e.line() != "echo a" {
		t.Fatalf("result %d, line %q", res, e.line())
	}
	e.start("$ ")
	if res := e.step(); res != editAccept || e.line() != "echo b" {
		t.Fatalf("result %d, line %q", res, e.line())
	}
	e.start("$ ")
	if res := e.step(); res != editMore || e.line() != "rest" {
		t.Fatalf("result %d, line %q", res, e.line())
	}
	if res := typeKeys(&e, "\n"); res != editAccept || e.line() != "rest" {
		t.Fatalf("Ctrl-J: result %d, line %q", res, e.line())
	}

	e.start("$ ")
	if res := typeKeys(&e, "abc\x03def"); res != editInterrupt || string(e.in) != "def" {
		t.Fatalf("Ctrl-C: result %d, left %q", res, e.in)
	}
	e.start("$ ")
	e.in = nil
	if res := typeKeys(&e, "\x04"); res != editEOF {
		t.Fatalf("Ctrl-D: result %d", res)
	}
	if res := typeKeys(&e, "\x1a"); res != editSuspend {
		t.Fatalf("Ctrl-Z: result %d", res)
	}
	if typeKeys(&e, "\x0c"); !e.clear {
		t.Fatal("Ctrl-L does not clear the screen")
	}
}

func TestEditorSplitInput(t *testing.T) {
	var e editor
	e.start("$ ")
	for _, part := range []string{"a", "\x1b", "[", "1;5", "D", "\xe6\x97", "\xa5", "\xc3", "\xa9", "\x1b", "O", "H", "\r"} {
		res := typeKeys(&e, part)
		if part == "\r" {
			if res != editAccept {
				t.Fatalf("result %d", res)
			}
			break
		}
		if res != editMore {
			t.Fatalf("after %q: result %d", part, res)
		}
	}
	wantLine(t, &e, "日éa", 0)
	// A lone ESC waits for the next key, as Alt.
	e.start("$ ")
	typeKeys(&e, "x\x1b")
	typeKeys(&e, "b")
	wantLine(t, &e, "x", 0)
}

func TestEditorHistory(t *testing.T) {
	e := editor{history: &history{entries: []string{"one", "for i in 1\ndo echo $i\ndone", "three"}}}
	e.start("$ ")
	typeKeys(&e, "new")
	typeKeys(&e, up)
	wantLine(t, &e, "three", 5)
	typeKeys(&e, up)
	// A multi-line entry comes back whole, with the cursor on its first
	// line, so that Up goes on to the entry before it.
	wantLine(t, &e, "for i in 1\ndo echo $i\ndone", 10)
	typeKeys(&e, up)
	wantLine(t, &e, "one", 3)
	typeKeys(&e, up)
	wantLine(t, &e, "one", 3)
	typeKeys(&e, down)
	wantLine(t, &e, "for i in 1\ndo echo $i\ndone", 26)
	// Within a multi-line entry, Up and Down move between its lines.
	typeKeys(&e, up)
	wantLine(t, &e, "for i in 1\ndo echo $i\ndone", 15)
	typeKeys(&e, up+"\x05"+left+"X")
	wantLine(t, &e, "for i in X1\ndo echo $i\ndone", 10)
	typeKeys(&e, down+down)
	wantLine(t, &e, "for i in X1\ndo echo $i\ndone", 27)
	typeKeys(&e, down)
	wantLine(t, &e, "three", 5)
	typeKeys(&e, "\x0e") // Ctrl-N
	wantLine(t, &e, "new", 3)
	typeKeys(&e, "\x10") // Ctrl-P
	typeKeys(&e, "\x10")
	// Edits last until the line ends.
	wantLine(t, &e, "for i in X1\ndo echo $i\ndone", 11)
	typeKeys(&e, "\x0e\x0e")
	wantLine(t, &e, "new", 3)

	e.start("$ ")
	typeKeys(&e, up+up)
	wantLine(t, &e, "for i in 1\ndo echo $i\ndone", 10)

	// Without history, Up does nothing.
	var bare editor
	bare.start("$ ")
	typeKeys(&bare, "x"+up+down)
	wantLine(t, &bare, "x", 1)
}

func TestHistoryFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.pb.zst"+historySuffix)
	h, err := openHistory(path)
	if err != nil || len(h.entries) != 0 {
		t.Fatalf("missing file: %v, %q", err, h.entries)
	}
	for _, entry := range []string{"echo a", "", "  ", "echo a", "for i in 1\ndo echo \"<$i>\"\ndone", "echo a", "日本"} {
		if err := h.add(entry); err != nil {
			t.Fatal(err)
		}
	}
	wantEntries := []string{"echo a", "for i in 1\ndo echo \"<$i>\"\ndone", "echo a", "日本"}
	if !slices.Equal(h.entries, wantEntries) {
		t.Fatalf("entries %q", h.entries)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := `"echo a"` + "\n" + `"for i in 1\ndo echo \"<$i>\"\ndone"` + "\n" + `"echo a"` + "\n" + `"日本"` + "\n"; string(data) != want {
		t.Fatalf("file %q, want %q", data, want)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, %v", info.Mode(), err)
	}
	// Damaged lines are skipped.
	if err := os.WriteFile(path, append(data, "not json\n\"last\""...), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err = openHistory(path)
	if err != nil || !slices.Equal(h.entries, append(wantEntries, "last")) {
		t.Fatalf("reloaded: %v, %q", err, h.entries)
	}

	// The history keeps the last maxHistory entries.
	for i := range maxHistory + 5 {
		if err := h.add(strconv.Itoa(i)); err != nil {
			t.Fatal(err)
		}
	}
	h, err = openHistory(path)
	if err != nil || len(h.entries) != maxHistory || h.entries[0] != "5" || h.entries[maxHistory-1] != strconv.Itoa(maxHistory+4) {
		t.Fatalf("capped: %v, %d entries from %q", err, len(h.entries), h.entries[0])
	}

	// A history that cannot be read is not saved.
	dir := t.TempDir()
	h, err = openHistory(dir)
	if err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("directory: %v", err)
	}
	if err := h.add("x"); err != nil || len(h.entries) != 1 {
		t.Fatalf("add without a file: %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("wrote into %s: %v", dir, entries)
	}
}

func TestParseKeyIncomplete(t *testing.T) {
	for _, b := range []string{"", "\x1b", "\x1b[", "\x1b[1;5", "\x1bO", "\xe6", "\xe6\x97", "\x1b\xe6"} {
		if _, n := parseKey([]byte(b)); n != 0 {
			t.Errorf("parseKey(%q) took %d bytes of an incomplete key", b, n)
		}
	}
}

func TestRuneWidth(t *testing.T) {
	for r, w := range map[rune]int{'a': 1, 'é': 1, '́': 0, '‍': 0, '日': 2, '가': 2, 'Ａ': 2, '😀': 2, '🚀': 2, '­': 1, '→': 1} {
		if got := runeWidth(r); got != w {
			t.Errorf("runeWidth(%U) = %d, want %d", r, got, w)
		}
	}
	if !slices.IsSortedFunc(wideRanges, func(a, b [2]rune) int { return int(a[0] - b[0]) }) {
		t.Fatal("wideRanges is not sorted")
	}
	for i, rg := range wideRanges {
		if rg[0] > rg[1] || i > 0 && wideRanges[i-1][1] >= rg[0] {
			t.Fatalf("bad range %X", rg)
		}
	}
}

// screen emulates the parts of an xterm-like terminal that the editor uses,
// with deferred wrapping and wide characters, on a screen with no bottom.
type screen struct {
	width, row, col int
	pending         bool // the cursor is past the last column
	cells           [][]string
}

func (s *screen) set(row, col int, text string) {
	for len(s.cells) <= row {
		s.cells = append(s.cells, nil)
	}
	for len(s.cells[row]) <= col {
		s.cells[row] = append(s.cells[row], " ")
	}
	s.cells[row][col] = text
}

func (s *screen) write(t *testing.T, out []byte) {
	t.Helper()
	text := []rune(string(out))
	for i := 0; i < len(text); i++ {
		r := text[i]
		switch {
		case r == '\r':
			s.col, s.pending = 0, false
		case r == '\n':
			s.row, s.pending = s.row+1, false
		case r == 0x1b:
			j := i + 2
			for text[j] < 0x40 {
				j++
			}
			n, err := strconv.Atoi(string(text[i+2 : j]))
			if err != nil {
				n = 1
			}
			param := string(text[i+2 : j])
			switch text[j] {
			case 'A':
				s.row = max(0, s.row-n)
			case 'C':
				s.col = min(s.width-1, s.col+n)
			case 'H':
				s.row, s.col = 0, 0
			case 'J':
				if param == "2" {
					s.cells = nil
					break
				}
				s.clearRow()
				s.cells = s.cells[:min(len(s.cells), s.row+1)]
			case 'K':
				s.clearRow()
			default:
				t.Fatalf("unexpected sequence %q", string(text[i:j+1]))
			}
			s.pending = false
			i = j
		default:
			w := runeWidth(r)
			if w == 0 {
				continue
			}
			if s.pending || s.col+w > s.width {
				s.row, s.col, s.pending = s.row+1, 0, false
			}
			s.set(s.row, s.col, string(r))
			if w == 2 {
				s.set(s.row, s.col+1, "")
			}
			s.col += w
			if s.col >= s.width {
				s.col, s.pending = s.width-1, true
			}
		}
	}
}

func (s *screen) clearRow() {
	if s.row < len(s.cells) && s.col < len(s.cells[s.row]) {
		s.cells[s.row] = s.cells[s.row][:s.col]
	}
}

func (s *screen) String() string {
	var rows []string
	for _, row := range s.cells {
		rows = append(rows, strings.TrimRight(strings.Join(row, ""), " "))
	}
	for len(rows) > 0 && rows[len(rows)-1] == "" {
		rows = rows[:len(rows)-1]
	}
	return strings.Join(rows, "|")
}

func TestEditorRedraw(t *testing.T) {
	for _, c := range []struct {
		name, before, input string
		width               int
		screen              string
		row, col            int
	}{
		{"short line", "", "echo hi", 80, "$ echo hi", 0, 9},
		{"after output without a newline", "foo", "x", 20, "foo|$ x", 0, 3},
		{"wrapped", "", "abcdefghijklmnop", 10, "$ abcdefgh|ijklmnop", 1, 8},
		{"cursor moved before the wrap", "", "abcdefghijklmnop" + strings.Repeat(left, 9), 10, "$ abcdefgh|ijklmnop", 0, 9},
		{"deleting across the wrap", "", "abcdefghijklmnop" + strings.Repeat(left, 9) + backspace, 10, "$ abcdefhi|jklmnop", 0, 8},
		{"a full row", "", "abcdefgh", 10, "$ abcdefgh", 1, 0},
		{"a full row, then backspace", "", "abcdefgh" + backspace, 10, "$ abcdefg", 0, 9},
		{"three rows cleared", "", strings.Repeat("x", 25) + "\x15", 10, "$", 0, 2},
		{"wide characters wrap whole", "", "ab日本", 5, "$ ab|日本", 1, 4},
		{"wide characters, cursor moved", "", "ab日本語" + left + left, 5, "$ ab|日本|語", 1, 2},
		{"control characters", "", "a\tb", 80, "$ a^Ib", 0, 6},
		{"combining accents", "", "éé" + left, 80, "$ ee", 0, 3},
		{"multi-line entry", "", up, 80, "$ for i in 1|> do echo $i|> done", 0, 12},
		{"multi-line entry, wrapped", "", up + down + down + left + "abcdefghijk", 10, "$ for i in| 1|> do echo|$i|> donabcde|fghijke", 5, 6},
		{"multi-line entry, line exactly full", "", up + "xxxxxxxx", 10, "$ for i in| 1xxxxxxxx|> do echo|$i|> done", 1, 9},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := editor{history: &history{entries: []string{"for i in 1\ndo echo $i\ndone"}}}
			s := &screen{width: c.width}
			s.write(t, []byte(c.before))
			e.start("$ ")
			s.write(t, []byte(newRow(c.width)))
			s.write(t, e.redraw(c.width))
			// Redraw after each key, as when typing.
			for _, k := range splitKeys(c.input) {
				typeKeys(&e, k)
				s.write(t, e.redraw(c.width))
			}
			if s.String() != c.screen || s.row-e.cursorRow != countRows(c.before) || s.row != c.row+countRows(c.before) || s.col != c.col {
				t.Fatalf("screen %q, cursor at %d,%d (editor row %d); want %q, cursor at %d,%d", s, s.row, s.col, e.cursorRow, c.screen, c.row, c.col)
			}
			// Enter leaves the line and moves to a new row.
			typeKeys(&e, "\r")
			s.write(t, e.finish(c.width, "\r\n"))
			if s.col != 0 || s.String() != c.screen {
				t.Fatalf("after Enter: screen %q, cursor at %d,%d", s, s.row, s.col)
			}
		})
	}
}

func TestEditorClearScreen(t *testing.T) {
	var e editor
	s := &screen{width: 20}
	s.write(t, []byte("old output\r\nmore\r\n"))
	e.start("$ ")
	s.write(t, e.redraw(20))
	typeKeys(&e, "ls\x0c")
	s.write(t, e.redraw(20))
	if s.String() != "$ ls" || s.row != 0 || s.col != 4 {
		t.Fatalf("screen %q, cursor at %d,%d", s, s.row, s.col)
	}
}

// splitKeys splits input into keys, so that a test redraws after each.
func splitKeys(input string) []string {
	var keys []string
	for b := []byte(input); len(b) > 0; {
		_, n := parseKey(b)
		keys = append(keys, string(b[:n]))
		b = b[n:]
	}
	return keys
}

func countRows(before string) int {
	if before == "" {
		return 0
	}
	return 1 + strings.Count(before, "\n")
}

func TestRedrawBytes(t *testing.T) {
	var e editor
	e.start("$ ")
	typeKeys(&e, "echo helo"+left+left)
	if got := fmt.Sprintf("%q", e.redraw(80)); got != `"\r\x1b[J$ echo helo\r\x1b[9C"` {
		t.Fatal(got)
	}
	typeKeys(&e, strings.Repeat("x", 80)+"\x01")
	if got := fmt.Sprintf("%q", e.redraw(80)); !strings.HasPrefix(got, `"\r\x1b[J$ echo hexxx`) || !strings.HasSuffix(got, `xxxlo\x1b[1A\r\x1b[2C"`) {
		t.Fatal(got)
	}
}
