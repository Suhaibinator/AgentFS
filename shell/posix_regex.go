package shell

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"math/bits"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// lineRegexp matches one line at a time. Go's regexp package has no
// assertion for the start or end of a word, so patterns that use one run on
// a small Pike VM over the compiled program. The assertions are encoded as
// empty named groups, which the VM evaluates instead of recording.
type lineRegexp struct {
	re            *regexp.Regexp
	prog          *syntax.Prog
	assert        []wordAssertion // by internal group number
	groups        []int           // user group number -> internal group number
	isWord        func(rune) bool
	longest       bool
	numGroup      int
	byteMode      bool
	byteBias      rune // offset for non-ASCII bytes when matching raw ripgrep patterns
	rejectInvalid bool
	strictNonWord bool // ripgrep requires a valid rune on the non-word side of -w and \B
	hasAssertions bool
	crlf, allowCR bool
}

type wordAssertion uint8

const (
	noAssertion wordAssertion = iota
	wordStartAssertion
	wordEndAssertion
	wordBoundaryAssertion
	notWordBoundaryAssertion
	previousNonWordAssertion
	nextNonWordAssertion
)

const (
	wordStartMarker       = "agentfsWordStart"
	wordEndMarker         = "agentfsWordEnd"
	wordBoundaryMarker    = "agentfsWordBoundary"
	notWordBoundaryMarker = "agentfsNotWordBoundary"
	previousNonWordMarker = "agentfsPreviousNonWord"
	nextNonWordMarker     = "agentfsNextNonWord"
)

// Each marker needs a unique name. The VM recognizes the prefix.
func wordMarker(kind wordAssertion, index int) string {
	name := wordStartMarker
	switch kind {
	case wordEndAssertion:
		name = wordEndMarker
	case wordBoundaryAssertion:
		name = wordBoundaryMarker
	case notWordBoundaryAssertion:
		name = notWordBoundaryMarker
	case previousNonWordAssertion:
		name = previousNonWordMarker
	case nextNonWordAssertion:
		name = nextNonWordMarker
	}
	return "(?P<" + name + strconv.Itoa(index) + ">)"
}

func asciiWordRune(r rune) bool {
	return r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
}

func unicodeWordRune(r rune) bool {
	return r == 0x200C || r == 0x200D || unicode.In(r, unicode.L, unicode.M, unicode.Nl, unicode.Nd, unicode.Pc)
}

func posixUnicodeWordRune(r rune) bool {
	if r < utf8.RuneSelf {
		return asciiWordRune(r)
	}
	return unicode.Is(posixAlnum, r) && unicode.Is(posixAssigned, r)
}

func compileLineRegexp(pattern string, isWord func(rune) bool) (*lineRegexp, error) {
	return compileLineRegexpMode(pattern, isWord, false, false, false)
}

func compilePOSIXLineRegexp(pattern string, utf8Locale bool) (*lineRegexp, error) {
	if utf8Locale {
		return compileLineRegexpMode(pattern, posixUnicodeWordRune, false, true, false)
	}
	return compileLineRegexpMode(pattern, asciiWordRune, true, false, false)
}

func compileLineRegexpMode(pattern string, isWord func(rune) bool, byteMode, rejectInvalid, needPositions bool) (*lineRegexp, error) {
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	matcher := &lineRegexp{
		re: re, isWord: isWord, numGroup: re.NumSubexp(),
		byteMode: byteMode, rejectInvalid: rejectInvalid,
	}
	names := re.SubexpNames()
	markers := false
	assertions := make([]wordAssertion, len(names))
	groups := []int{0}
	for i, name := range names {
		switch {
		case i == 0:
		case strings.HasPrefix(name, wordStartMarker):
			assertions[i], markers = wordStartAssertion, true
		case strings.HasPrefix(name, wordEndMarker):
			assertions[i], markers = wordEndAssertion, true
		case strings.HasPrefix(name, wordBoundaryMarker):
			assertions[i], markers = wordBoundaryAssertion, true
		case strings.HasPrefix(name, notWordBoundaryMarker):
			assertions[i], markers = notWordBoundaryAssertion, true
		case strings.HasPrefix(name, previousNonWordMarker):
			assertions[i], markers = previousNonWordAssertion, true
		case strings.HasPrefix(name, nextNonWordMarker):
			assertions[i], markers = nextNonWordAssertion, true
		default:
			groups = append(groups, i)
		}
	}
	if !markers && !rejectInvalid && !needPositions {
		return matcher, nil
	}
	matcher.hasAssertions = markers
	parsed, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		return nil, err
	}
	prog, err := syntax.Compile(parsed.Simplify())
	if err != nil {
		return nil, err
	}
	matcher.prog, matcher.assert, matcher.groups = prog, assertions, groups
	matcher.numGroup = len(groups) - 1
	return matcher, nil
}

// Longest selects leftmost-longest matches, as POSIX sed requires.
func (m *lineRegexp) Longest() {
	m.longest = true
	m.re.Longest()
}

func (m *lineRegexp) NumSubexp() int { return m.numGroup }

// The C locale treats each input byte as one character. Go regular
// expressions operate on runes, so give each byte its own rune and retain
// source offsets for sed captures. ASCII input needs no translation.
func regexpByteInput(input string, wantOffsets bool) (string, byteOffsets) {
	return encodeByteInput(input, wantOffsets, 0)
}

// Every translated rune represents one source byte. For each 64 bytes
// of encoded input keep a bit at each rune start and the count of earlier
// runes. Counting set bits before a capture boundary recovers its original
// offset in constant time without storing an integer for every byte.
type byteOffsets []struct {
	earlier int
	starts  uint64
}

func (offsets byteOffsets) original(pos int) int {
	block := offsets[pos/64]
	before := uint64(1)<<(pos%64) - 1
	return block.earlier + bits.OnesCount64(block.starts&before)
}

func encodeByteInput(input string, wantOffsets bool, bias rune) (string, byteOffsets) {
	high := 0
	for i := range len(input) {
		high += int(input[i] >> 7)
	}
	if high == 0 {
		return input, nil
	}
	// Both supported mappings have a fixed width for bytes 0x80..0xff.
	size := len(input) + high*(utf8.RuneLen(bias+utf8.RuneSelf)-1)
	var encoded strings.Builder
	encoded.Grow(size)
	var offsets byteOffsets
	if wantOffsets {
		offsets = make(byteOffsets, size/64+1) // include the final boundary
	}
	for i := range len(input) {
		if wantOffsets {
			pos := encoded.Len()
			offsets[pos/64].starts |= uint64(1) << (pos % 64)
		}
		r := rune(input[i])
		if r >= utf8.RuneSelf {
			r += bias
		}
		encoded.WriteRune(r)
	}
	count := 0
	for i := range offsets {
		offsets[i].earlier = count
		count += bits.OnesCount64(offsets[i].starts)
	}
	return encoded.String(), offsets
}

func (m *lineRegexp) useVM(input string) bool {
	return m.hasAssertions || m.crlf && strings.ContainsAny(input, "\r\n") || m.rejectInvalid && !utf8.ValidString(input)
}

func (m *lineRegexp) MatchString(s string) bool {
	return m.matchString(context.Background(), s)
}

func (m *lineRegexp) matchString(ctx context.Context, s string) bool {
	if m.byteMode {
		s, _ = encodeByteInput(s, false, m.byteBias)
	}
	if m.useVM(s) {
		return m.exec(ctx, s, 0, false) != nil
	}
	return m.re.MatchString(s)
}

func (m *lineRegexp) Match(b []byte) bool {
	return m.matchContext(context.Background(), b)
}

func (m *lineRegexp) matchContext(ctx context.Context, b []byte) bool {
	if !m.byteMode && !m.hasAssertions && !m.crlf && (!m.rejectInvalid || utf8.Valid(b)) {
		return m.re.Match(b)
	}
	return m.matchString(ctx, string(b))
}

// matchOffsets streams non-overlapping matches using offsets in the original
// input. Keeping the whole line in the VM preserves anchors and word borders
// while advancing past each match.
func (m *lineRegexp) matchOffsets(ctx context.Context, text string, includeEnd bool) iter.Seq2[int, int] {
	return func(yield func(int, int) bool) {
		for match := range m.matchIndices(ctx, text, false, includeEnd) {
			if !yield(match[0], match[1]) {
				return
			}
		}
	}
}

// Yield one match at a time, optionally retaining internal submatch offsets
// for ripgrep replacement. Word assertions stay in the internal numbering.
func (m *lineRegexp) matchIndices(ctx context.Context, text string, captures, includeEnd bool) iter.Seq[[]int] {
	return func(yield func([]int) bool) {
		input := text
		var offsets byteOffsets
		if m.byteMode {
			input, offsets = encodeByteInput(input, true, m.byteBias)
		}
		useVM := m.useVM(input) || slices.ContainsFunc(m.prog.Inst, func(inst syntax.Inst) bool {
			return inst.Op == syntax.InstEmptyWidth
		})
		for pos, previousEnd := 0, -1; pos <= len(input); {
			if err := ctx.Err(); err != nil {
				return
			}
			var match []int
			if useVM {
				match = m.exec(ctx, input, pos, true)
			} else {
				if captures {
					match = m.re.FindStringSubmatchIndex(input[pos:])
				} else {
					match = m.re.FindStringIndex(input[pos:])
				}
				for i, index := range match {
					if index >= 0 {
						match[i] += pos
					}
				}
			}
			if match == nil {
				return
			}
			start, end := match[0], match[1]
			// Ripgrep can select a final unterminated line by its end
			// anchor, but does not report a submatch past the last byte.
			if !includeEnd && start == len(input) {
				return
			}
			if start != end || end != previousEnd {
				if offsets != nil {
					for i, at := range match {
						if at >= 0 {
							match[i] = offsets.original(at)
						}
					}
				}
				if !yield(match) {
					return
				}
			}
			pos, previousEnd = end, end
			if start == end {
				_, width := utf8.DecodeRuneInString(input[pos:])
				pos += max(width, 1)
			}
		}
	}
}

// FindAllSubmatchIndex follows regexp.Regexp.FindAllSubmatchIndex.
func (m *lineRegexp) FindAllSubmatchIndex(b []byte, n int) [][]int {
	if !m.byteMode && !m.hasAssertions && !m.crlf && (!m.rejectInvalid || utf8.Valid(b)) {
		return m.re.FindAllSubmatchIndex(b, n)
	}
	input := string(b)
	var offsets byteOffsets
	if m.byteMode {
		input, offsets = encodeByteInput(input, true, m.byteBias)
	}
	var matches [][]int
	if m.useVM(input) {
		matches = m.findVMSubmatches(input, n)
	} else {
		matches = m.re.FindAllStringSubmatchIndex(input, n)
	}
	if offsets != nil {
		for _, match := range matches {
			for i, pos := range match {
				if pos >= 0 {
					match[i] = offsets.original(pos)
				}
			}
		}
	}
	return matches
}

func (m *lineRegexp) findVMSubmatches(input string, n int) [][]int {
	var all [][]int
	for pos, prevEnd := 0, -1; (n < 0 || len(all) < n) && pos <= len(input); {
		caps := m.exec(context.Background(), input, pos, true)
		if caps == nil {
			break
		}
		accept := true
		if caps[1] == pos {
			if caps[0] == prevEnd {
				accept = false
			}
			if pos < len(input) {
				_, width := utf8.DecodeRuneInString(input[pos:])
				pos += width
			} else {
				pos++
			}
		} else {
			pos = caps[1]
		}
		prevEnd = caps[1]
		if accept {
			user := make([]int, 2*len(m.groups))
			for i, group := range m.groups {
				user[2*i], user[2*i+1] = caps[2*group], caps[2*group+1]
			}
			all = append(all, user)
		}
	}
	return all
}

type vmThread struct {
	pc   uint32
	caps []int
}

type vmQueue struct {
	threads []vmThread
	seen    []bool
}

func (q *vmQueue) reset() {
	q.threads = q.threads[:0]
	clear(q.seen)
}

type vmPosition struct {
	pos                  int
	prev, next           rune
	flag                 syntax.EmptyOp
	invalid, invalidPrev bool
}

func (m *lineRegexp) runeContext(input string, pos int) vmPosition {
	at := vmPosition{pos: pos, prev: -1, next: -1}
	if pos > 0 {
		var width int
		at.prev, width = utf8.DecodeLastRuneInString(input[:pos])
		at.invalidPrev = at.prev == utf8.RuneError && width == 1
	}
	if pos < len(input) {
		var width int
		at.next, width = utf8.DecodeRuneInString(input[pos:])
		at.invalid = at.next == utf8.RuneError && width == 1
	}
	at.flag = syntax.EmptyOpContext(at.prev, at.next)
	if m.crlf {
		// A pair is a single line break. An unpaired CR or LF is
		// also a boundary, without splitting the physical input line.
		if at.prev == '\r' && at.next == '\n' {
			at.flag &^= syntax.EmptyBeginLine | syntax.EmptyEndLine
		} else {
			if at.prev == '\r' {
				at.flag |= syntax.EmptyBeginLine
			}
			if at.next == '\r' {
				at.flag |= syntax.EmptyEndLine
			}
		}
	}
	if m.strictNonWord && at.invalidPrev && !utf8.RuneStart(input[pos-1]) {
		// Rust regex decodes the left side of a word assertion from
		// the last leading byte in its four-byte window, even when a
		// valid character is followed by stray continuation bytes.
		for i := pos - 2; i >= max(0, pos-utf8.UTFMax); i-- {
			if utf8.RuneStart(input[i]) {
				r, width := utf8.DecodeRuneInString(input[i:pos])
				if r != utf8.RuneError || width > 1 {
					at.prev, at.invalidPrev = r, false
				}
				break
			}
		}
	}
	return at
}

func (m *lineRegexp) add(q *vmQueue, pc uint32, at vmPosition, caps []int) {
	if q.seen[pc] {
		return
	}
	q.seen[pc] = true
	inst := &m.prog.Inst[pc]
	switch inst.Op {
	case syntax.InstFail:
	case syntax.InstAlt, syntax.InstAltMatch:
		m.add(q, inst.Out, at, caps)
		m.add(q, inst.Arg, at, caps)
	case syntax.InstEmptyWidth:
		if syntax.EmptyOp(inst.Arg)&^at.flag == 0 {
			m.add(q, inst.Out, at, caps)
		}
	case syntax.InstNop:
		m.add(q, inst.Out, at, caps)
	case syntax.InstCapture:
		group := int(inst.Arg / 2)
		if group < len(m.assert) && m.assert[group] != noAssertion {
			before, after := at.prev >= 0 && m.isWord(at.prev), at.next >= 0 && m.isWord(at.next)
			switch m.assert[group] {
			case wordStartAssertion:
				if before || !after {
					return
				}
			case wordEndAssertion:
				if !before || after {
					return
				}
			case wordBoundaryAssertion:
				if before == after {
					return
				}
			case notWordBoundaryAssertion:
				if before != after || m.strictNonWord && (at.invalidPrev || at.invalid) {
					return
				}
			case previousNonWordAssertion:
				if before || m.strictNonWord && at.invalidPrev {
					return
				}
			case nextNonWordAssertion:
				if after || m.strictNonWord && at.invalid {
					return
				}
			}
			m.add(q, inst.Out, at, caps)
			return
		}
		if int(inst.Arg) < len(caps) {
			old := caps[inst.Arg]
			caps[inst.Arg] = at.pos
			m.add(q, inst.Out, at, caps)
			caps[inst.Arg] = old
		} else {
			m.add(q, inst.Out, at, caps)
		}
	default:
		q.threads = append(q.threads, vmThread{pc: pc, caps: append([]int(nil), caps...)})
	}
}

// exec returns the internal capture positions of the first match at or
// after start, or nil if there is no match or ctx was canceled.
func (m *lineRegexp) exec(ctx context.Context, input string, start int, captures bool) []int {
	ncap := 2
	if captures {
		ncap = max(2*(len(m.assert)), 2)
	}
	clist := &vmQueue{seen: make([]bool, len(m.prog.Inst))}
	nlist := &vmQueue{seen: make([]bool, len(m.prog.Inst))}
	var matched []int
	at := m.runeContext(input, start)
	// add copies captures into each queued thread, so all starting
	// positions can share this seed instead of allocating one per rune.
	caps := make([]int, ncap)
	for i := range caps {
		caps[i] = -1
	}
	for step := 0; ; step++ {
		if step%1024 == 0 && ctx.Err() != nil {
			return nil
		}
		if matched == nil {
			caps[0] = at.pos
			m.add(clist, uint32(m.prog.Start), at, caps)
		}
		width := 0
		if at.pos < len(input) {
			_, width = utf8.DecodeRuneInString(input[at.pos:])
		}
		if len(clist.threads) == 0 && (matched != nil || width == 0) {
			break
		}
		var nextAt vmPosition
		if width > 0 {
			nextAt = m.runeContext(input, at.pos+width)
		}
		for i := 0; i < len(clist.threads); i++ {
			t := clist.threads[i]
			inst := &m.prog.Inst[t.pc]
			if inst.Op == syntax.InstMatch {
				t.caps[1] = at.pos
				if !captures {
					return t.caps
				}
				if !m.longest {
					matched = t.caps
					break
				}
				if matched == nil || t.caps[0] < matched[0] || t.caps[0] == matched[0] && at.pos > matched[1] {
					matched = t.caps
				}
				continue
			}
			if width == 0 || at.invalid && m.rejectInvalid || m.crlf && !m.allowCR && (at.next == '\r' || at.next == '\n') {
				continue
			}
			var ok bool
			switch inst.Op {
			case syntax.InstRuneAny:
				ok = true
			case syntax.InstRuneAnyNotNL:
				ok = at.next != '\n' && (!m.crlf || at.next != '\r')
			default:
				ok = inst.MatchRune(at.next)
			}
			if ok {
				m.add(nlist, inst.Out, nextAt, t.caps)
			}
		}
		if width == 0 {
			break
		}
		clist, nlist = nlist, clist
		nlist.reset()
		at = nextAt
	}
	return matched
}

// posixDialect selects the POSIX regular expression syntax of a command.
type posixDialect struct {
	extended bool
	// sed reads GNU sed's character escapes, such as \t and \x41, including
	// inside bracket expressions.
	sed bool
	// backreferenceHint completes the diagnostic for \1 through \9.
	backreferenceHint   string
	byteMode            bool
	unicodeClasses      bool
	ignoreCase          bool
	gnuGrep             bool
	shellBracketEscapes bool
	shellGlob           bool
	fnmatch             bool
	gitWildmatch        bool
	warning             func(string)
	// Ranges and named classes can simplify to the same program as a
	// list of literals. GNU sed needs the distinction for empty matches.
	noteLocaleBracket func()
	// After a Bash wildcard, record the first branch of a nested
	// bracket to recognize when a second wildcard is reached.
	globChoice *string
}

var errRegexTrailingBackslash = errors.New("trailing backslash (\\) in regular expression")

// translatePOSIX converts a POSIX basic or extended regular expression,
// with the GNU extensions both GNU and BSD tools document, into Go syntax.
func translatePOSIX(pattern string, dialect posixDialect) (string, error) {
	if dialect.gnuGrep && len(pattern) >= 4 && strings.HasPrefix(pattern, "[:") && strings.HasSuffix(pattern, ":]") &&
		posixClassNames[pattern[2:len(pattern)-2]] {
		return "", errors.New("character class syntax is [[:space:]], not [:space:]")
	}
	t := posixTranslator{pattern: pattern, dialect: dialect}
	return t.translate()
}

func (t *posixTranslator) translate() (string, error) {
	t.lastAtom, t.branchStart = -1, true
	if t.dialect.sed {
		t.dialect.noteLocaleBracket = func() {
			t.localeBrackets = append(t.localeBrackets, t.out.Len())
		}
	}
	if err := t.run(); err != nil {
		return "", err
	}
	return t.out.String(), nil
}

type posixTranslator struct {
	pattern     string
	dialect     posixDialect
	out         strings.Builder
	lastAtom    int  // output offset where the last quantifiable atom begins
	quantified  bool // whether that atom already has a quantifier
	branchStart bool
	groups      []int
	markers     int

	localeBrackets []int // output offsets of sed's ranges and named classes
}

func (t *posixTranslator) atom(text string) {
	t.lastAtom, t.quantified, t.branchStart = t.out.Len(), false, false
	t.out.WriteString(text)
}

func (t *posixTranslator) assertion(text string) {
	t.lastAtom, t.quantified, t.branchStart = -1, false, false
	t.out.WriteString(text)
}

func (t *posixTranslator) literal(r rune) {
	t.atom(posixRunePattern(r, t.dialect))
}

// A quantifier applied to a quantified atom repeats the whole expression,
// which Go spells with a group. GNU sed rejects this in basic syntax.
func (t *posixTranslator) quantify(q string) error {
	if t.quantified && t.dialect.sed && !t.dialect.extended {
		return errors.New("invalid preceding regular expression")
	}
	// A zero repeat removes the whole preceding atom, including any
	// locale-sensitive brackets inside a group.
	if q == "{0}" || q == "{0,0}" {
		n, _ := slices.BinarySearch(t.localeBrackets, t.lastAtom)
		t.localeBrackets = t.localeBrackets[:n]
	}
	if t.quantified {
		inner := t.out.String()[t.lastAtom:]
		prefix := t.out.String()[:t.lastAtom]
		t.out.Reset()
		t.out.WriteString(prefix)
		t.out.WriteString("(?:")
		t.out.WriteString(inner)
		t.out.WriteString(")")
	}
	t.out.WriteString(q)
	t.quantified = true
	return nil
}

func (t *posixTranslator) run() error {
	p := t.pattern
	for i := 0; i < len(p); {
		c := p[i]
		switch {
		case c == '\\':
			if i+1 == len(p) {
				return errRegexTrailingBackslash
			}
			next, err := t.escape(i + 1)
			if err != nil {
				return err
			}
			i = next
			continue
		case c == '[':
			class, next, err := posixBracketDialect(p, i, t.dialect)
			if err != nil {
				return err
			}
			t.atom(class)
			i = next
			continue
		case c == '.':
			t.atom(".")
		case c == '*':
			if t.lastAtom < 0 {
				if t.dialect.extended {
					if !t.dialect.gnuGrep {
						return errors.New("repetition operator * has no preceding expression")
					}
					if t.dialect.warning != nil {
						t.dialect.warning("* at start of expression")
					}
					break
				}
				t.literal('*')
			} else if err := t.quantify("*"); err != nil {
				return err
			}
		case c == '^':
			if t.dialect.extended || t.branchStart {
				t.assertion("^")
			} else {
				t.literal('^')
			}
		case c == '$':
			rest := p[i+1:]
			if t.dialect.extended || rest == "" || strings.HasPrefix(rest, `\)`) || strings.HasPrefix(rest, `\|`) {
				t.assertion("$")
			} else {
				t.literal('$')
			}
		case t.dialect.extended && (c == '+' || c == '?'):
			if t.lastAtom < 0 {
				return fmt.Errorf("repetition operator %c has no preceding expression", c)
			}
			if err := t.quantify(string(c)); err != nil {
				return err
			}
		case t.dialect.extended && c == '{':
			if t.lastAtom < 0 && t.dialect.sed {
				return errors.New("invalid preceding regular expression")
			}
			interval, next, ok, err := posixInterval(p, i+1, "}")
			if err != nil {
				return err
			}
			if !ok {
				t.literal('{')
				break
			}
			if t.lastAtom < 0 {
				return errors.New("interval {...} has no preceding expression")
			}
			if err := t.quantify(interval); err != nil {
				return err
			}
			i = next
			continue
		case t.dialect.extended && c == '(':
			t.open()
		case t.dialect.extended && c == ')':
			if len(t.groups) == 0 && t.dialect.gnuGrep {
				t.literal(')')
			} else if err := t.close(); err != nil {
				return err
			}
		case t.dialect.extended && c == '|':
			t.alternate()
		default:
			r, width := decodePOSIXRune(p[i:], t.dialect.byteMode)
			t.literal(r)
			i += width
			continue
		}
		i++
	}
	if len(t.groups) > 0 {
		return errors.New("unmatched ( or \\(")
	}
	return nil
}

func (t *posixTranslator) open() {
	t.groups = append(t.groups, t.out.Len())
	t.out.WriteByte('(')
	t.lastAtom, t.quantified, t.branchStart = -1, false, true
}

func (t *posixTranslator) close() error {
	if len(t.groups) == 0 {
		return errors.New("unmatched ) or \\)")
	}
	start := t.groups[len(t.groups)-1]
	t.groups = t.groups[:len(t.groups)-1]
	t.out.WriteByte(')')
	t.lastAtom, t.quantified, t.branchStart = start, false, false
	return nil
}

func (t *posixTranslator) alternate() {
	t.out.WriteByte('|')
	t.lastAtom, t.quantified, t.branchStart = -1, false, true
}

// escape translates the escape whose character is at i and returns the
// offset after it.
func (t *posixTranslator) escape(i int) (int, error) {
	p := t.pattern
	c := p[i]
	if !t.dialect.extended {
		switch c {
		case '(':
			t.open()
			return i + 1, nil
		case ')':
			return i + 1, t.close()
		case '|':
			t.alternate()
			return i + 1, nil
		case '{':
			if t.lastAtom < 0 {
				// GNU grep reads a leading \{ as a literal brace.
				if t.dialect.sed {
					return 0, errors.New("invalid preceding regular expression")
				}
				t.literal('{')
				return i + 1, nil
			}
			interval, next, ok, err := posixInterval(p, i+1, `\}`)
			if err != nil {
				return 0, err
			}
			if !ok {
				return 0, errors.New("unmatched \\{ or invalid interval")
			}
			return next, t.quantify(interval)
		case '+', '?':
			if t.lastAtom < 0 {
				t.literal(rune(c))
				return i + 1, nil
			}
			return i + 1, t.quantify(string(c))
		}
	}
	switch c {
	case '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return 0, errors.New("regex backreferences are unsupported. " + t.dialect.backreferenceHint)
	case '<', '>':
		kind := wordStartAssertion
		if c == '>' {
			kind = wordEndAssertion
		}
		t.markers++
		t.assertion(wordMarker(kind, t.markers))
		return i + 1, nil
	case 'b', 'B':
		if t.dialect.unicodeClasses {
			kind := wordBoundaryAssertion
			if c == 'B' {
				kind = notWordBoundaryAssertion
			}
			t.markers++
			t.assertion(wordMarker(kind, t.markers))
		} else {
			t.assertion(`\` + string(c))
		}
		return i + 1, nil
	case '`':
		t.assertion(`\A`)
		return i + 1, nil
	case '\'':
		t.assertion(`\z`)
		return i + 1, nil
	case 'w', 'W', 's', 'S':
		name := "word"
		if c == 's' || c == 'S' {
			name = "space"
		}
		class := shellGlobClass(name, t.dialect.unicodeClasses)
		if c == 'W' || c == 'S' {
			class = "^" + class
		}
		t.atom("[" + class + "]")
		return i + 1, nil
	}
	if t.dialect.sed && !strings.ContainsRune("dox", rune(c)) {
		if r, next, ok := sedCharacterEscape(p, i); ok {
			t.literal(r)
			return next, nil
		}
	}
	// Any other escaped character stands for itself.
	r, width := decodePOSIXRune(p[i:], t.dialect.byteMode)
	t.literal(r)
	return i + width, nil
}

// sedCharacterEscape reads GNU sed's escapes for a single character, with
// the escape letter at i.
func sedCharacterEscape(p string, i int) (rune, int, bool) {
	switch p[i] {
	case 'n':
		return '\n', i + 1, true
	case 't':
		return '\t', i + 1, true
	case 'r':
		return '\r', i + 1, true
	case 'f':
		return '\f', i + 1, true
	case 'v':
		return '\v', i + 1, true
	case 'a':
		return '\a', i + 1, true
	case 'c':
		if i+1 < len(p) && p[i+1] < utf8.RuneSelf {
			return rune(unicode.ToUpper(rune(p[i+1])) ^ 0x40), i + 2, true
		}
	case 'd', 'o', 'x':
		base, width := 10, 3
		digits := "0123456789"
		switch p[i] {
		case 'o':
			base, digits = 8, "01234567"
		case 'x':
			base, width, digits = 16, 2, "0123456789abcdefABCDEF"
		}
		end := i + 1
		for end < len(p) && end < i+1+width && strings.IndexByte(digits, p[end]) >= 0 {
			end++
		}
		if end == i+1 {
			return 0, 0, false
		}
		value, err := strconv.ParseUint(p[i+1:end], base, 32)
		if err != nil || value > 0xff {
			return 0, 0, false
		}
		return rune(value), end, true
	}
	return 0, 0, false
}

// posixInterval reads "m}", "m,}", "m,n}" or the GNU ",n}" after an opening
// brace, where close is the closing spelling. ok is false when the text is
// not an interval at all.
func posixInterval(p string, i int, close string) (string, int, bool, error) {
	end := strings.Index(p[i:], close)
	if end < 0 {
		return "", 0, false, nil
	}
	body := p[i : i+end]
	low, high, comma := strings.Cut(body, ",")
	isNumber := func(s string) bool {
		if s == "" {
			return false
		}
		for j := 0; j < len(s); j++ {
			if s[j] < '0' || s[j] > '9' {
				return false
			}
		}
		return true
	}
	if !(isNumber(low) || comma && low == "") || high != "" && !isNumber(high) || !comma && low == "" {
		if body == "" || strings.Count(body, ",") > 1 && strings.Trim(body, "0123456789,") == "" {
			return "", 0, false, errors.New("invalid content of \\{\\}")
		}
		return "", 0, false, nil
	}
	const maxRepeat = 1000
	parse := func(s string) (int, error) {
		value, err := strconv.Atoi(s)
		if err != nil || value > maxRepeat {
			return 0, fmt.Errorf("regex repetition count %s exceeds the supported maximum of %d", s, maxRepeat)
		}
		return value, nil
	}
	lowValue := 0
	if low != "" {
		var err error
		if lowValue, err = parse(low); err != nil {
			return "", 0, false, err
		}
	}
	interval := "{" + strconv.Itoa(lowValue)
	if comma {
		interval += ","
		if high != "" {
			highValue, err := parse(high)
			if err != nil {
				return "", 0, false, err
			}
			if highValue < lowValue {
				return "", 0, false, errors.New("invalid content of \\{\\}: the minimum exceeds the maximum")
			}
			interval += strconv.Itoa(highValue)
		}
	}
	return interval + "}", i + end + len(close), true, nil
}

var posixClassNames = map[string]bool{
	"alpha": true, "upper": true, "lower": true, "digit": true, "xdigit": true, "alnum": true,
	"space": true, "blank": true, "punct": true, "print": true, "graph": true, "cntrl": true,
}

var errUnmatchedBracket = errors.New("unmatched [, [^, [:, [., or [=")
var errInvalidRangeEnd = errors.New("invalid range end")

// posixBracketEnd returns the offset after the bracket expression opening at
// start, without validating its contents.
func posixBracketEnd(p string, start int) (int, bool) {
	i := start + 1
	if i < len(p) && p[i] == '^' {
		i++
	}
	if i < len(p) && p[i] == ']' {
		i++
	}
	for i < len(p) {
		switch {
		case p[i] == ']':
			return i + 1, true
		case p[i] == '[' && i+1 < len(p) && strings.IndexByte(":=.", p[i+1]) >= 0:
			end := strings.Index(p[i+2:], string(p[i+1])+"]")
			if end < 0 {
				return 0, false
			}
			i += end + 4
			continue
		}
		i++
	}
	return 0, false
}

// posixBracketDialect translates a bracket expression for the caller's syntax.
func posixBracketDialect(p string, start int, dialect posixDialect) (string, int, error) {
	i := start + 1
	var class strings.Builder
	class.WriteByte('[')
	negated := i < len(p) && (p[i] == '^' || (dialect.shellGlob || dialect.gitWildmatch) && p[i] == '!')
	if negated {
		class.WriteByte('^')
		i++
	}
	header := class.Len()
	// fnmatch folds individual characters and range endpoints. Named
	// classes, collating symbols and equivalence classes remain exact.
	foldFind := dialect.fnmatch && dialect.ignoreCase
	if foldFind {
		dialect.ignoreCase = false
	}
	invalidAt := 0
	nested := 0
	var matched bracketMatch
	member := func(rangeEnd bool) (rune, bool, error) {
		if i >= len(p) {
			return 0, false, errUnmatchedBracket
		}
		if p[i] == '[' && i+1 < len(p) && strings.IndexByte(":=.", p[i+1]) >= 0 {
			kind := p[i+1]
			if dialect.shellGlob && !negated {
				matched.nested(p, i, class.Len(), rangeEnd, dialect.fnmatch)
			}
			// Only a collating symbol can serve as a glob range
			// endpoint. Other forms start with a literal '[' here.
			if dialect.gitWildmatch && kind != ':' || dialect.shellGlob && rangeEnd && kind != '.' {
				i++
				return '[', true, nil
			}
			if dialect.shellGlob && kind == '=' {
				// Bash recognizes exactly one character in [=x=]. Unlike
				// a collating symbol, it does not start a range.
				r, width := utf8.DecodeRuneInString(p[i+2:])
				if width == 0 || !strings.HasPrefix(p[i+2+width:], "=]") {
					i++
					return '[', true, nil
				}
				if nested == 0 {
					nested = i
				}
				i += width + 4
				fmt.Fprintf(&class, `\x{%X}`, r)
				// After a failed equivalence test Bash reads the next
				// character as another member, even a closing bracket.
				// A negated expression must take this path to match.
				if !dialect.fnmatch && i < len(p) && p[i] == ']' {
					if negated || matched.continueAfterEquivalence(p, i, class.String(), dialect) {
						class.WriteString(`\x{5D}`)
						i++
					}
				}
				return 0, false, nil
			}
			var end int
			if dialect.shellGlob && kind == ':' {
				// With no closing colon Bash resumes at the colon,
				// while fnmatch treats the inner '[' literally.
				close := strings.IndexAny(p[i+2:], "[]")
				if close < 0 {
					return 0, false, errUnmatchedBracket
				}
				if close == 0 || p[i+2+close] != ']' || p[i+1+close] != ':' {
					i++
					return '[', dialect.fnmatch, nil
				}
				end = close - 1
			} else {
				end = strings.Index(p[i+2:], string(kind)+"]")
				if end < 0 {
					return 0, false, errUnmatchedBracket
				}
			}
			if dialect.shellGlob && nested == 0 {
				nested = i
			}
			name := p[i+2 : i+2+end]
			i += end + 4
			if kind == ':' {
				if dialect.shellGlob {
					if dialect.fnmatch && !posixClassNames[name] {
						if invalidAt == 0 {
							invalidAt = class.Len()
						}
						return 0, false, nil
					}
					class.WriteString(shellGlobClass(name, dialect.unicodeClasses))
					return 0, false, nil
				}
				if !posixClassNames[name] {
					return 0, false, fmt.Errorf("invalid character class name %q", name)
				}
				if dialect.noteLocaleBracket != nil {
					dialect.noteLocaleBracket()
				}
				// GNU grep -i treats either case class as alphabetic,
				// including letters that have no case distinction.
				if dialect.gnuGrep && dialect.ignoreCase && (name == "upper" || name == "lower") {
					name = "alpha"
				}
				if translated, ok := unicodePOSIXClasses[name]; ok && dialect.unicodeClasses {
					class.WriteString(translated)
				} else {
					class.WriteString("[:")
					class.WriteString(name)
					class.WriteString(":]")
				}
				return 0, false, nil
			}
			r, width := utf8.DecodeRuneInString(name)
			if width == 0 || width != len(name) {
				if dialect.shellGlob {
					if dialect.fnmatch && invalidAt == 0 {
						invalidAt = class.Len()
					}
					return 0, false, nil
				}
				return 0, false, errors.New("invalid collation character")
			}
			return r, true, nil
		}
		if dialect.shellBracketEscapes && p[i] == '\\' && i+1 < len(p) {
			r, width := decodePOSIXRune(p[i+1:], dialect.byteMode)
			i += 1 + width
			return r, true, nil
		}
		if dialect.sed && p[i] == '\\' && i+1 < len(p) && !strings.ContainsRune("dox", rune(p[i+1])) {
			if r, next, ok := sedCharacterEscape(p, i+1); ok {
				i = next
				return r, true, nil
			}
		}
		r, width := decodePOSIXRune(p[i:], dialect.byteMode)
		i += width
		return r, true, nil
	}
	for first := true; ; first = false {
		if i >= len(p) {
			return "", nested, errUnmatchedBracket
		}
		if p[i] == ']' && !first {
			if invalidAt != 0 {
				// fnmatch stops at the first invalid member. A positive
				// match can already have succeeded before reaching it.
				if !negated && invalidAt > header {
					return class.String()[:invalidAt] + "]", i + 1, nil
				}
				return `[^\s\S]`, i + 1, nil
			}
			if dialect.shellGlob && class.Len() == header {
				// A class of only ignored members matches no characters.
				if negated {
					return `[\s\S]`, i + 1, nil
				}
				return `[^\s\S]`, i + 1, nil
			}
			class.WriteByte(']')
			if matched.offset != 0 {
				expression, next := matched.pattern(p, class.String(), i+1, dialect.globChoice)
				return expression, next, nil
			}
			return foldPOSIXBracket(class.String(), dialect), i + 1, nil
		}
		collating := dialect.shellGlob && strings.HasPrefix(p[i:], "[.")
		low, isChar, err := member(false)
		if err != nil {
			return "", 0, err
		}
		hasRange := i+1 < len(p) && p[i] == '-' && p[i+1] != ']'
		if !isChar && !collating {
			// Git clears the previous range endpoint after a named
			// class, so the following '-' starts a new member.
			if !dialect.shellGlob && !dialect.gitWildmatch && hasRange {
				return "", 0, errInvalidRangeEnd
			}
			continue
		}
		if foldFind && !collating {
			low = unicode.ToLower(low)
		}
		if hasRange {
			i++
			if !dialect.shellGlob && p[i] == '[' && i+1 < len(p) && p[i+1] == ':' {
				return "", 0, errInvalidRangeEnd
			}
			highCollating := foldFind && strings.HasPrefix(p[i:], "[.")
			high, validHigh, err := member(true)
			if err != nil {
				return "", 0, err
			}
			// An invalid collating endpoint consumes the whole range.
			if !isChar || !validHigh {
				continue
			}
			if foldFind && !highCollating {
				high = unicode.ToLower(high)
			}
			// glibc's C.UTF-8 fnmatch has wide collation weights only
			// through U+00FF. After case conversion, a missing lower
			// weight skips the range and a missing upper weight leaves
			// just the lower endpoint. The byte fallback is independent.
			if dialect.fnmatch && dialect.unicodeClasses {
				if low > unicode.MaxLatin1 {
					continue
				}
				if high > unicode.MaxLatin1 {
					high = low
				}
			}
			if foldFind {
				writeFindFoldedRange(&class, low, high)
				continue
			}
			if high >= low {
				if dialect.noteLocaleBracket != nil {
					dialect.noteLocaleBracket()
				}
				fmt.Fprintf(&class, `\x{%X}-\x{%X}`, low, high)
				continue
			}
			// Bash ignores a descending range. Git checks the first
			// member before reading the range and retains it literally.
			if dialect.shellGlob {
				continue
			}
			if !dialect.gitWildmatch {
				return "", 0, errInvalidRangeEnd
			}
		} else if !isChar {
			continue
		} else if foldFind && !collating {
			writeFindFoldedRange(&class, low, low)
			continue
		}
		fmt.Fprintf(&class, `\x{%X}`, low)
	}
}
