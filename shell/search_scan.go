package shell

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"iter"
	"strconv"
	"time"
)

// binarySearch selects how a search treats input that contains a NUL byte.
type binarySearch uint8

const (
	// binaryAsText searches the bytes as text (-a).
	binaryAsText binarySearch = iota
	// binaryConvert searches the rest of the input with NUL as a line
	// terminator and suppresses matching lines, as rg does for named inputs.
	binaryConvert
	// binaryQuit stops searching the file, as rg does during traversal.
	binaryQuit
	// binaryGrep is GNU grep's handling: NUL terminates lines, and the first
	// selected line is reported on standard error instead of printed.
	binaryGrep
)

// splitSearchLines yields slices of data without their line terminators.
func splitSearchLines(data []byte, terminators string) iter.Seq2[int, []byte] {
	return func(yield func(int, []byte) bool) {
		rest := data
		for i := 0; len(rest) > 0; i++ {
			end := bytes.IndexAny(rest, terminators)
			if end < 0 {
				yield(i, rest)
				return
			}
			if !yield(i, rest[:end]) {
				return
			}
			rest = rest[end+1:]
		}
	}
}

// searchRun keeps the compiled query and output state shared by all inputs
// in one invocation. Each call to search has its own counts and context.
type searchRun struct {
	started                                         time.Time
	stats                                           *searchStats
	call                                            *Call
	options                                         *textSearch
	ripgrep                                         bool
	patterns                                        []*lineRegexp
	literal                                         []byte
	nameEnd                                         string
	without, multiline, needPositions, countMatches bool

	printedGroup, printedHeading bool
	wroteOutput                  bool
	matched, searched            bool
	outputErr                    error
}

func (s *searchRun) writeResult(value string) error {
	out, buffered := s.call.Stdout.(*bufferedUtilityOutput)
	switch {
	case buffered && s.ripgrep:
		s.outputErr = out.writeRipgrep(value)
	case buffered && len(value) >= out.Size() && !s.options.flags['o']:
		// GNU grep writes whole records with fwrite. With -o it writes
		// the terminator separately, so a final full block stays pending.
		s.outputErr = writeGNUBlock(out, []byte(value), !s.wroteOutput)
	default:
		s.outputErr = writeText(s.call.Stdout, value)
	}
	s.wroteOutput = s.wroteOutput || len(value) > 0
	return s.outputErr
}

func (s *searchRun) selects(line []byte) bool {
	flags := s.options.flags
	for _, pattern := range s.patterns {
		if pattern.Match(line) {
			return !flags['v']
		}
	}
	return flags['v']
}

// search reads one input. It returns stopTextSearch when -q has found a
// match, which ends the whole search.
func (s *searchRun) search(ctx context.Context, name string, data []byte, prefix, explicit, streamed bool, stdin io.Reader, shared *redirectFile) (result error) {
	options, flags := s.options, s.options.flags
	mode := s.inputMode(explicit)
	s.searched = true
	var bom bool
	if s.ripgrep {
		var err error
		data, bom, err = options.encoding.decode(data)
		if err != nil {
			return fmt.Errorf("%s: Invalid or incomplete multibyte or wide character", name)
		}
	}
	first := 0
	if len(s.literal) != 0 {
		first = bytes.Index(data, s.literal)
		if first < 0 {
			return ctx.Err()
		}
	}
	var stats *searchStats
	var reportJSON *jsonReport
	if s.stats != nil {
		options.styleBytes = 0
		start := time.Now()
		stats = &searchStats{searches: 1, searched: int64(len(data))}
		defer func() {
			stats.elapsed = time.Since(start)
			if stats.printed > 0 {
				stats.printed -= options.styleBytes
			}
			if stats.lines > 0 {
				stats.withMatch = 1
			}
			if reportJSON != nil {
				if !reportJSON.began {
					return
				}
				if result == nil {
					result = reportJSON.end()
				}
			}
			s.stats.add(stats)
		}()
	}
	name = options.displayPath(name)
	header := ""
	if !flags['h'] && (prefix || flags['H']) {
		header = name + ":"
		if flags['0'] {
			header = name + s.nameEnd
		}
	}
	output := s.writeResult
	if stats != nil && !flags['c'] && !flags['q'] && !flags['l'] && !s.without {
		output = func(value string) error {
			stats.printed += int64(len(value))
			return s.writeResult(value)
		}
	}
	if options.heading && header != "" && !flags['c'] && !flags['l'] && !s.without {
		output = options.headingOutput(output, options.style(pathStyle, name)+s.nameEnd, &s.printedHeading)
		header = ""
		s.printedGroup = false
	}
	nul := -1
	if mode != binaryAsText {
		nul = bytes.IndexByte(data, 0)
	}
	// A mapped file is sampled once. Beyond that sample ripgrep only
	// inspects the lines selected by the matcher for binary bytes.
	const bufferSize = 64 << 10
	if !streamed && s.ripgrep && nul >= bufferSize {
		nul = s.mappedNUL(ctx, data, nul)
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if nul < 0 {
		mode = binaryAsText
	} else if stats != nil {
		stats.searched = int64(nul)
		if mode == binaryQuit && nul < 64<<10 {
			stats.searched = 0
		}
	}
	if options.json && !flags['q'] {
		reportJSON = &jsonReport{ctx: ctx, run: s, path: jsonBytes(name), stats: stats, data: data, binary: nul}
		if mode == binaryConvert {
			// JSON retains the original bytes in every reported line.
			mode = binaryAsText
			if streamed {
				stats.searched = int64(len(data))
			}
		}
	}
	count, selected := 0, 0
	// GNU grep -m leaves seekable stdin just after the final selected
	// record, even if it prints more records as trailing context. An
	// unterminated last record has no delimiter to include in the offset.
	resumeAfterMatch := func(offset int) {
		if !s.ripgrep && stdin != nil && selected == options.maxCount {
			restoreReadAhead(stdin, int64(max(0, len(data)-offset)))
		}
	}
	found := func() (bool, error) {
		// GNU grep -L reports the ordinary match status. Ripgrep
		// --files-without-match succeeds when a name was emitted.
		if stats != nil {
			if !s.without {
				s.matched = true
			}
			selected++
			count++
			return false, nil
		}
		if s.without {
			if !s.ripgrep {
				s.matched = true
			}
			return true, nil
		}
		s.matched = true
		selected++
		count++
		if flags['q'] {
			return true, stopTextSearch
		}
		if flags['l'] {
			return true, output(options.style(pathStyle, name) + s.nameEnd)
		}
		return false, nil
	}
	finish := func() error {
		if stats != nil && selected > 0 {
			if flags['l'] && !flags['q'] {
				return output(options.style(pathStyle, name) + s.nameEnd)
			}
			if s.without {
				return nil
			}
		}
		if s.without {
			if s.ripgrep {
				s.matched = true
			}
			return output(options.style(pathStyle, name) + s.nameEnd)
		}
		if flags['c'] && !flags['q'] && !flags['l'] && (selected != 0 || !s.ripgrep || options.includeZero) {
			end := "\n"
			if s.ripgrep {
				end = options.outputEnd()
			}
			return output(options.styleHeader(header, ":") + strconv.Itoa(count) + end)
		}
		return nil
	}
	if s.multiline {
		if mode == binaryQuit {
			return nil
		}
		report := found
		if mode == binaryConvert && !flags['c'] && !flags['q'] && !flags['l'] && !s.without {
			report = func() (bool, error) {
				if stop, err := found(); stop || err != nil {
					return stop, err
				}
				prefix := ""
				if header != "" {
					prefix = options.style(pathStyle, name) + ": "
				}
				return true, output(fmt.Sprintf("%sbinary file matches (found \"\\0\" byte around offset %d)\n", prefix, nul))
			}
		}
		stop, err := s.searchMultiline(ctx, data, header, output, report, stats, reportJSON)
		if stop || err != nil {
			return err
		}
		return finish()
	}
	if mode == binaryGrep {
		if flags['I'] {
			return finish()
		}
		offset := 0
		for _, line := range splitSearchLines(data, "\n\x00") {
			if selected == options.maxCount {
				break
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			offset += len(line) + 1
			if !s.selects(line) {
				continue
			}
			if stop, err := found(); stop || err != nil {
				return err
			}
			resumeAfterMatch(offset)
			if !flags['c'] {
				// The diagnostic replaces a selected group. GNU grep only
				// writes the separator when the next text group starts.
				s.printedGroup = true
				return reportTextOperand(s.call, "grep", fmt.Errorf("%s: binary file matches", name))
			}
		}
		return finish()
	}
	// searchLines searches text lines and reports whether it printed one.
	searchLines := func(text []byte) (printed, stop bool, err error) {
		showContext := options.showContext && !s.without && !flags['l'] && !flags['q'] && !flags['c']
		var around contextLines
		if showContext {
			around = s.contextLines(ctx, text, header, output)
			around.json = reportJSON
		}
		// A shared stdin may already be partway through the file. Keep
		// its initial offset before output changes the file size.
		base := 0
		input, _ := stdin.(*fileInput)
		if input != nil {
			base = int(input.Size()) - len(text)
		}
		// A mapped file stays at its original size. With a match limit
		// on redirected stdin, ripgrep can read its newly published
		// output while collecting trailing context.
		follow := s.ripgrep && input != nil && showContext && options.after > 0 &&
			mode == binaryAsText && !bom && options.encoding.fallback == nil && reportJSON == nil &&
			!(flags['U'] && options.recordEnd == "\n" && s.patterns[0].hasLineAnchor())
		// Start at the first possible match's record, keeping the full
		// text for offsets and context. Binary inputs pass only a fragment.
		offset, firstLine := 0, 0
		if mode == binaryAsText && first > 0 {
			// Bound the backward scan on very long records. If no delimiter
			// is nearby, fall back to the ordinary forward scan.
			const lookback = 4 << 10
			from := max(0, first-lookback)
			if end := bytes.LastIndexByte(text[from:first], options.recordEnd[0]); end >= 0 {
				offset = from + end + 1
				if flags['n'] || showContext {
					firstLine = bytes.Count(text[:offset], []byte(options.recordEnd))
				}
			}
		}
		for i := firstLine; ; i++ {
			if err := ctx.Err(); err != nil {
				return printed, true, err
			}
			if follow && selected == options.maxCount && around.after > 0 && input.Len() > 0 &&
				(offset >= len(text) || bytes.IndexByte(text[offset:], options.recordEnd[0]) < 0) {
				if offset > len(text) {
					// The previous read ended without a line terminator.
					offset = len(text)
					i--
				}
				text = input.file.data[base:]
				around.data = text
				_, _ = input.Seek(0, io.SeekEnd)
			}
			if offset >= len(text) {
				break
			}
			if shared != nil && selected == options.maxCount {
				break
			}
			limited := selected == options.maxCount
			if limited && around.after == 0 {
				// The first short stdin read goes through Rust's 8 KiB
				// buffer. The next command can still read the remainder.
				const stdinBuffer = 8192
				if follow && len(data) > stdinBuffer && offset <= stdinBuffer {
					_, _ = input.Seek(int64(base+stdinBuffer), io.SeekStart)
				}
				break
			}
			line, _, _ := bytes.Cut(text[offset:], []byte(options.recordEnd))
			start := offset
			offset += len(line) + 1
			subject := options.subject(line, offset <= len(text))
			selection := subject
			if options.crlf && flags['U'] {
				// A pattern matching CR but never LF can use the line scanner.
				selection = line
			} else if options.crlfTextEnd && offset <= len(text) && len(subject) == len(line) {
				// An absolute end anchor sees the unpaired LF while
				// selecting the record. The printer strips it for offsets.
				selection = text[start:offset]
			}
			if limited && !s.ripgrep || !s.selects(selection) {
				if around.after > 0 || showContext && options.passthru {
					around.after = max(0, around.after-1)
					if err := around.line(i, line, start); err != nil {
						return printed, true, err
					}
				}
				continue
			}
			if limited {
				// Within trailing context rg retains the match separator.
				around.after--
				around.last = i
			} else {
				if stop, err := found(); stop || err != nil {
					return printed, true, err
				}
				resumeAfterMatch(offset)
				if showContext {
					if err := around.before(ctx, i, start, options.before); err != nil {
						return printed, true, err
					}
					around.after = options.after
				}
			}
			if !limited && s.countMatches || stats != nil {
				hits := 0
				if !flags['v'] && reportJSON == nil {
					for range s.patterns[0].matchOffsets(ctx, string(subject), offset <= len(text)) {
						hits++
					}
					if err := ctx.Err(); err != nil {
						return printed, true, err
					}
				}
				if stats != nil {
					stats.lines++
					stats.matches += hits
					if selected == options.maxCount {
						// Mapped searches count through the last selected line,
						// including a match inside trailing context. Streams
						// report the position before the current buffer.
						through := min(offset, len(data))
						if streamed {
							through = (through - 1) / bufferSize * bufferSize
						} else if nul >= 0 {
							through = min(through, nul)
						}
						stats.searched = int64(through)
					}
				}
				if s.countMatches && !limited {
					count += hits - 1
				}
			}
			if flags['c'] || flags['l'] || flags['q'] || s.without {
				continue
			}
			if reportJSON != nil {
				if err := reportJSON.record("match", i, start, offset, false); err != nil {
					return printed, true, err
				}
				continue
			}
			if s.needPositions {
				wrote, err := s.printLineMatches(ctx, string(line), header, i, start, offset <= len(text), false, output)
				printed = printed || wrote
				if err != nil {
					return printed, true, err
				}
				continue
			}
			if flags['o'] && !s.ripgrep {
				continue // GNU grep selects inverted lines without printing their text.
			}
			printed = true
			terminated := offset <= len(text)
			record := options.plainLine(string(line), terminated, false)
			if s.ripgrep {
				if err := s.writeLine(header, i, -1, start, options.matchSeparator, record, output); err != nil {
					return printed, true, err
				}
				continue
			}
			prefix := options.matchPrefix(header, i, -1, start)
			// GNU grep writes the prefix separately. A prefixed line that just
			// fills the first block stays buffered until the next write.
			if _, buffered := s.call.Stdout.(*bufferedUtilityOutput); buffered && prefix != "" {
				if err := output(prefix); err != nil {
					return printed, true, err
				}
				prefix = ""
			}
			if err := output(prefix + record.body + record.end); err != nil {
				return printed, true, err
			}
		}
		if shared != nil && around.after > 0 && offset <= len(text) {
			return printed, false, around.follow(ctx, shared, base, offset)
		}
		return printed, false, nil
	}
	if mode == binaryAsText {
		if _, stop, err := searchLines(data); stop || err != nil {
			return err
		}
		return finish()
	}
	// Streams sniff three bytes for a BOM, then consume complete lines
	// in 64 KiB buffers. Do not print any line in the buffer containing
	// the NUL. A mapped reader can print up to the selected binary line.
	early := 0
	if !(mode == binaryQuit && flags['c']) {
		switch {
		case !streamed && nul >= bufferSize:
			early = bytes.LastIndexByte(data[:nul], '\n') + 1
		case streamed && nul >= bufferSize:
			early = bytes.LastIndexByte(data[:nul/bufferSize*bufferSize], '\n') + 1
		case streamed && !bom && nul >= 3:
			early = bytes.LastIndexByte(data[:3], '\n') + 1
		}
	}
	printed, stop, err := searchLines(data[:early])
	if stop || err != nil {
		return err
	}
	if selected == options.maxCount && options.after == 0 {
		return finish()
	}
	notePrefix := ""
	if header != "" {
		notePrefix = options.style(pathStyle, name) + ": "
	}
	binaryNote := fmt.Sprintf("(found \"\\0\" byte around offset %d)\n", nul)
	// During a directory walk ripgrep stops searching a binary file,
	// discarding any count, and warns if it already printed a line.
	if mode == binaryQuit {
		if printed {
			return output(notePrefix + "WARNING: stopped searching binary file after match " + binaryNote)
		}
		return nil
	}
	if printed {
		return output(notePrefix + "binary file matches " + binaryNote)
	}
	// A named input is searched with NUL as a line terminator, and the
	// first match is reported in place of the line.
	for _, line := range splitSearchLines(data[early:], "\n\x00") {
		if selected == options.maxCount {
			break
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !s.selects(line) {
			continue
		}
		if stop, err := found(); stop || err != nil {
			return err
		}
		if stats != nil {
			stats.lines++
			stats.matches++
		}
		if !flags['c'] && !flags['q'] && !flags['l'] && !s.without {
			return output(notePrefix + "binary file matches " + binaryNote)
		}
	}
	return finish()
}

func (s *searchRun) inputMode(explicit bool) binarySearch {
	flags := s.options.flags
	switch {
	case flags['a'] || s.options.recordEnd == "\x00":
		return binaryAsText
	case !s.ripgrep:
		return binaryGrep
	case explicit || s.options.binary:
		return binaryConvert
	}
	return binaryQuit
}

func (s *searchRun) mappedNUL(ctx context.Context, data []byte, nul int) int {
	for {
		if ctx.Err() != nil {
			return -1
		}
		start := bytes.LastIndexByte(data[:nul], '\n') + 1
		end := len(data)
		if n := bytes.IndexByte(data[nul:], '\n'); n >= 0 {
			end = nul + n
		}
		if s.selects(s.options.subject(data[start:end], end < len(data))) {
			return nul
		}
		next := bytes.IndexByte(data[end:], 0)
		if next < 0 {
			return -1
		}
		nul = end + next
	}
}
