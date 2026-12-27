package shell

import (
	"bytes"
	"context"
	"iter"
	"regexp/syntax"
	"strings"
)

// Like ripgrep, use ordinary line counting when -U has no effect on the
// pattern. Explicit text anchors still require the entire haystack.
func (m *lineRegexp) needsWholeInput(terminator rune) bool {
	for _, inst := range m.prog.Inst {
		switch inst.Op {
		case syntax.InstEmptyWidth:
			anchor := syntax.EmptyOp(inst.Arg)
			if anchor&(syntax.EmptyBeginText|syntax.EmptyEndText) != 0 || m.crlf && anchor&(syntax.EmptyBeginLine|syntax.EmptyEndLine) != 0 {
				return true
			}
		case syntax.InstRuneAnyNotNL:
			if terminator != '\n' {
				return true
			}
		case syntax.InstRuneAny:
			return true
		case syntax.InstRune, syntax.InstRune1:
			if inst.MatchRune(terminator) {
				return true
			}
		}
	}
	return false
}

// In multiline mode ripgrep buffers the whole LF stream for line
// anchors, even when the matcher can count one record at a time.
func (m *lineRegexp) hasLineAnchor() bool {
	for _, inst := range m.prog.Inst {
		if inst.Op == syntax.InstEmptyWidth && syntax.EmptyOp(inst.Arg)&(syntax.EmptyBeginLine|syntax.EmptyEndLine) != 0 {
			return true
		}
	}
	return false
}

// An inverted multiline search skips to the next record after the
// first match. A second match on the same line must not exclude more
// lines, even if it would extend beyond the end of the first match.
func (m *lineRegexp) excludedLines(ctx context.Context, text string, separator byte) iter.Seq2[int, int] {
	return func(yield func(int, int) bool) {
		input := text
		var offsets byteOffsets
		if m.byteMode {
			input, offsets = encodeByteInput(text, true, m.byteBias)
		}
		useVM := m.useVM(input)
		for pos := 0; pos < len(input) && ctx.Err() == nil; {
			var match []int
			if useVM {
				match = m.exec(ctx, input[pos:], 0, true)
			} else {
				match = m.re.FindStringIndex(input[pos:])
			}
			if match == nil {
				return
			}
			start, end := pos+match[0], pos+match[1]
			if start == end || input[end-1] != separator {
				if n := strings.IndexByte(input[end:], separator); n >= 0 {
					end += n + 1
				} else {
					end = len(input)
				}
			}
			pos = end
			if offsets != nil {
				start, end = offsets.original(start), offsets.original(end)
			}
			if !yield(start, end) {
				return
			}
		}
	}
}

// A match ending in a separator belongs to the preceding line. Two
// matches separated by an unselected line start distinct groups.
func multilineGap(data []byte, separator byte, start, end, next int) bool {
	if end > start && data[end-1] == separator {
		end--
	}
	return bytes.Count(data[end:next], []byte{separator}) > 1
}

// A non-preview -M omission reports the count for the entire run of
// adjacent matching lines. Look ahead only in this mode. Replaying the
// iterator avoids retaining a potentially unbounded list of locations.
func multilineCounts(matches iter.Seq2[int, int], data []byte, separator byte) iter.Seq[int] {
	return func(yield func(int) bool) {
		count, lo, hi := 0, 0, 0
		for start, end := range matches {
			if count > 0 && multilineGap(data, separator, lo, hi, start) {
				if !yield(count) {
					return
				}
				count = 0
			}
			count++
			lo, hi = start, end
		}
		if count != 0 {
			yield(count)
		}
	}
}

// Show the first line of a match for --vimgrep. If that line is too
// long, rg prints the omission and continues to the next fragment.
// The limit in this mode excludes the line terminator.
func (o *textSearch) multilineLocation(line string, start, end, count int) (string, bool, error) {
	long := o.overWidth(line, false)
	if long && !o.preview {
		return o.omission("", false, count), false, nil
	}
	if !long && !o.color {
		return o.trimmed(line), true, nil
	}
	h := o.highlight(line, false)
	if err := h.add(start, end); err != nil {
		return "", false, err
	}
	return h.body(), !long, nil
}

// Merge the stream of non-overlapping match spans with the stream of
// input lines. Hold one pending span, even for matches covering the whole
// file. A match ending in a newline belongs to the preceding line.
func (s *searchRun) searchMultiline(ctx context.Context, data []byte, header string, output func(string) error, found func() (bool, error), stats *searchStats, reportJSON *jsonReport) (bool, error) {
	o, pattern := s.options, s.patterns[0]
	flags := o.flags
	summary := flags['c'] || flags['l'] || flags['L'] || flags['q']
	if flags['v'] && summary {
		// The multiline summary sink counts occurrences in the selected
		// ranges. Inverted ranges contain no occurrences.
		return false, nil
	}
	text := string(data)
	matches := pattern.matchOffsets(ctx, text, true)
	if flags['v'] {
		matches = pattern.excludedLines(ctx, text, o.recordEnd[0])
	} else if o.template != nil && !summary {
		replaced, spans, err := o.replaceMatches(ctx, pattern, text, true, true)
		if err != nil {
			return false, err
		}
		text, data, matches = replaced, []byte(replaced), spans
	}
	vim := o.vimgrep && !summary && !flags['o'] && !flags['v'] && reportJSON == nil
	var nextCount func() (int, bool)
	if o.maxColumns > 0 && !o.preview && s.needPositions && !summary && !flags['o'] && reportJSON == nil {
		var stopCount func()
		nextCount, stopCount = iter.Pull(multilineCounts(matches, data, o.recordEnd[0]))
		defer stopCount()
	}
	next, stop := iter.Pull2(matches)
	defer stop()
	start, end, ok := next()
	around := s.contextLines(ctx, data, header, output)
	around.json = reportJSON
	// JSON combines adjacent matching records into one multiline event.
	groupLine, groupStart, groupEnd := -1, 0, 0
	flush := func() error {
		if groupLine < 0 {
			return nil
		}
		err := reportJSON.record("match", groupLine, groupStart, groupEnd, true)
		groupLine = -1
		return err
	}
	offset, selectedCount, last := 0, 0, -2
	// When a limit interrupts the final multiline group, rg's final
	// context pass repeats the record that exhausted the budget.
	tailLine, tailOffset := -1, 0
	var tail []byte
	// --column is relative to the start of an adjacent group. -o uses
	// each match's start within that group, including continuation lines.
	base, firstColumn, groupMatches := 0, -1, 0
	shown := false
	for i, line := range splitSearchLines(data, o.recordEnd) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		pos := offset
		offset += len(line) + 1
		hit := ok && start < offset
		selected := hit != flags['v']
		if !selected || flags['v'] {
			if err := flush(); err != nil {
				return false, err
			}
		}
		// A contiguous match group occupies one slot, even inside
		// trailing context. Inverted results occupy one slot per line.
		continuation := selected && last+1 == i && !flags['v']
		limited := o.maxCount >= 0 && selectedCount >= o.maxCount
		if limited && !continuation {
			if around.after == 0 {
				if flags['v'] && ok && start < pos {
					start, end, ok = next()
				}
				break
			}
			if !flags['v'] && around.after == 1 && ok {
				tailLine, tailOffset, tail = i, pos, line
			}
			if selected {
				around.after--
			}
		}
		if selected && !continuation {
			if !summary {
				selectedCount++
				if o.passthru && selectedCount == o.maxCount && !flags['v'] {
					tailLine, tailOffset, tail = i, pos, line
				}
			}
			base = pos
			if hit {
				firstColumn = start - base
			}
			if nextCount != nil {
				groupMatches, _ = nextCount()
			}
		}
		terminated := offset <= len(data)
		raw := text[pos : offset-1]
		content := o.subject(line, terminated)
		lineText := raw[:len(content)]
		var colored highlightedLine
		long := s.needPositions && o.overWidth(raw, terminated)
		// If the multiline printer has positions it styles every fragment,
		// including reset-only highlights when the user cleared match colors.
		style := o.color && (s.needPositions || stats != nil)
		highlight := hit && !flags['v'] && !summary && !flags['o'] && !vim && (style || long && o.preview)
		if highlight {
			colored = o.highlightLine(lineText, long)
		}
		if selected {
			if stats != nil {
				stats.lines++
			}
			if o.showContext && !summary && !limited {
				if err := around.before(ctx, i, pos, o.before); err != nil {
					return false, err
				}
				around.after = o.after
			}
			last = i
			if flags['v'] {
				if stop, err := found(); stop || err != nil {
					return stop, err
				}
			}
		}
		for ok && start < offset {
			if !flags['v'] {
				if start >= pos {
					if summary {
						selectedCount++
					}
					if stats != nil {
						stats.matches++
					}
					if stop, err := found(); stop || err != nil {
						return stop, err
					}
				}
				lo, hi := max(0, start-pos), min(len(content), end-pos)
				switch {
				case vim && !shown:
					body, done, err := o.multilineLocation(lineText, lo, hi, groupMatches)
					if err != nil {
						return false, err
					}
					if err := output(o.matchPrefix(header, i, lo, pos) + body + o.outputEnd()); err != nil {
						return false, err
					}
					shown = done
				case highlight:
					if err := colored.add(lo, hi); err != nil {
						return false, err
					}
				case flags['o'] && !summary && hi > lo:
					if err := output(o.matchPrefix(header, i, start-base, start) + o.matchBody(lineText[lo:hi], true) + o.outputEnd()); err != nil {
						return false, err
					}
				}
			}
			if end > offset {
				break
			}
			start, end, ok = next()
			shown = false
		}
		if selected && reportJSON != nil {
			if groupLine < 0 {
				groupLine, groupStart = i, pos
			}
			groupEnd = offset
		} else if selected && !summary && !vim && (!flags['o'] || flags['v']) {
			record := o.plainLine(raw, terminated, false)
			body, ending := record.body+record.notice, record.end
			if (s.needPositions || stats != nil) && !flags['v'] {
				body, ending = o.trimmed(lineText), o.outputEnd()
			}
			if long && !o.preview {
				body = o.omission("", false, groupMatches)
			} else if highlight {
				body = colored.body()
			}
			if err := output(o.matchPrefix(header, i, firstColumn, pos) + body + ending); err != nil {
				return false, err
			}
		} else if !selected && !summary && (around.after > 0 || o.passthru) {
			around.after = max(0, around.after-1)
			if err := around.line(i, line, pos); err != nil {
				return false, err
			}
		}
	}
	if err := flush(); err != nil {
		return false, err
	}
	// The multiline searcher reads ahead by one group before reporting
	// it. If the last context line interrupted a gap, consume just that
	// pending group to tell whether the final context pass was reached.
	if tailLine >= 0 && tailLine > last {
		for ok {
			lo, hi := start, end
			start, end, ok = next()
			if ok && multilineGap(data, o.recordEnd[0], lo, hi, start) {
				break
			}
		}
	}
	if tailLine >= 0 && !ok && ctx.Err() == nil {
		if err := around.line(tailLine, tail, tailOffset); err != nil {
			return false, err
		}
	}
	if stats != nil && ok {
		stats.searched = min(stats.searched, int64(end))
	}
	return false, ctx.Err()
}
