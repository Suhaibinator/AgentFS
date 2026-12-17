package shell

import (
	"context"
	"iter"
	"regexp/syntax"
)

// Like ripgrep, use ordinary line counting when -U has no effect on the
// pattern. Explicit text anchors still require the entire haystack.
func (m *lineRegexp) needsWholeInput(terminator rune) bool {
	for _, inst := range m.prog.Inst {
		switch inst.Op {
		case syntax.InstEmptyWidth:
			if syntax.EmptyOp(inst.Arg)&(syntax.EmptyBeginText|syntax.EmptyEndText) != 0 {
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
	if o.template != nil && !summary && !flags['v'] {
		replaced, spans, err := o.replaceMatches(ctx, pattern, text, true, true)
		if err != nil {
			return false, err
		}
		data, matches = []byte(replaced), spans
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
	offset, groups, last := 0, 0, -2
	column := -1
	for i, line := range splitSearchLines(data, o.recordEnd) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		pos := offset
		offset += len(line) + 1
		hit := ok && start < offset
		selected := hit != flags['v']
		if !selected {
			if err := flush(); err != nil {
				return false, err
			}
		}
		if selected && last+1 != i {
			groups++
		}
		if o.maxCount >= 0 && groups > o.maxCount {
			break
		}
		if hit && start >= pos {
			column = start - pos
		}
		if !hit {
			column = -1
		}
		firstColumn := column
		var colored highlightedLine
		preview := s.needPositions && o.tooLong(string(line), offset <= len(data))
		// If the multiline printer has positions it styles every fragment,
		// including reset-only highlights when the user cleared match colors.
		style := o.color && (s.needPositions || stats != nil)
		highlight := hit && !flags['v'] && !summary && !flags['o'] && (style || preview)
		if highlight {
			colored = o.highlight(string(line), offset <= len(data))
		}
		if selected {
			if stats != nil {
				stats.lines++
			}
			if o.showContext && !summary {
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
					if stats != nil {
						stats.matches++
					}
					column = start - pos
					if stop, err := found(); stop || err != nil {
						return stop, err
					}
				}
				if highlight {
					if err := colored.add(max(0, start-pos), min(len(line), end-pos)); err != nil {
						return false, err
					}
				}
				if flags['o'] && !summary {
					lo, hi := max(start, pos), min(end, offset-1)
					if hi > lo {
						if err := output(o.matchPrefix(header, i, column, start) + o.matchBody(string(data[lo:hi]), true) + o.recordEnd); err != nil {
							return false, err
						}
					}
				}
			}
			if end > offset {
				break
			}
			start, end, ok = next()
		}
		if selected && reportJSON != nil {
			if groupLine < 0 {
				groupLine, groupStart = i, pos
			}
			groupEnd = offset
		} else if selected && !summary && (!flags['o'] || flags['v']) {
			body := o.lineBody(string(line), offset <= len(data), false)
			if highlight {
				body = colored.body()
			}
			if err := output(o.matchPrefix(header, i, firstColumn, pos) + body + o.recordEnd); err != nil {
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
	return false, ctx.Err()
}
