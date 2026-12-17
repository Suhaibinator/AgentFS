package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Suhaibinator/AgentFS/internal/searchscope"
)

func grepCommand(ctx context.Context, c *Call) error {
	return runTextSearch(ctx, c, false)
}

func rgCommand(ctx context.Context, c *Call) error {
	return runTextSearch(ctx, c, true)
}

const grepUsage = "Usage: grep [OPTION]... PATTERNS [FILE]...\nTry 'grep --help' for more information."

var stopTextSearch = errors.New("search finished")

var unsupportedRipgrepMultiline = errors.New(`the literal "\n" is not allowed in a regex

Consider enabling multiline mode with the --multiline flag (or -U for short).
When multiline mode is enabled, new line characters can be matched.`)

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

const rgUsage = `Usage: rg [OPTIONS] PATTERN [PATH ...]
       rg [OPTIONS] -e PATTERN ... [PATH ...]

      --files              List paths without searching their contents
  -g, --glob GLOB          Include or exclude paths
  -t, --type TYPE          Include a file type (-T to exclude)
  -L, --follow             Follow symbolic links
  -d, --max-depth N        Limit directory descent
  -E, --encoding LABEL     Decode input using a specified encoding
  -f, --file FILE          Read patterns from a file or stdin
  -e, --regexp PATTERN     Add a search pattern
  -F, --fixed-strings      Match literal strings
  -a, --text               Search text containing NUL bytes
  -o, --only-matching      Print each match on its own line
  -U, --multiline          Allow matches to cross line boundaries
      --multiline-dotall   Let . match newlines in multiline mode
  -S, --smart-case         Ignore case unless a pattern contains uppercase
  -i, --ignore-case        Ignore case
  -s, --case-sensitive     Match case (default)
  -v, --invert-match       Select lines that do not match
  -w, --word-regexp        Match whole words
  -x, --line-regexp        Match whole lines
  -b, --byte-offset        Show zero-based byte offsets
      --column             Show one-based byte columns
      --vimgrep            Print a location for each match
      --heading            Group results under file names
  -n, --line-number        Show line numbers
  -N, --no-line-number     Suppress line numbers
      --count-matches      Count occurrences
  -A, --after-context N    Show N following lines
  -B, --before-context N   Show N preceding lines
  -C, --context N          Show N lines on either side
  -m, --max-count N        Stop after N matching lines per file
  -c, --count              Count matching lines
  -l, --files-with-matches Show matching file names
      --files-without-match Show file names without matches
  -q, --quiet              Report matches through exit status
  -H, --with-filename      Prefix matches with the file name
  -I, --no-filename        Suppress file name prefixes
      --hidden             Include hidden files and directories
      --ignore-file FILE   Read additional ignore patterns
      --no-ignore          Search without applying ignore rules
  -h, --help               Show this help
`

// Search failures use status 2, while status 1 indicates zero matching lines.
func runTextSearch(ctx context.Context, c *Call, ripgrep bool) error {
	ctx, release := searchscope.Begin(ctx)
	defer release()
	command := "grep"
	if ripgrep {
		command = "rg"
	}
	failure := func(err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		diagnostic := fmt.Sprintf("%s: %s\n", command, err)
		if !ripgrep && err.Error() == grepUsage {
			diagnostic = grepUsage + "\n"
		}
		if _, ok := errors.AsType[usageError](err); ok {
			diagnostic += "usage: " + commandForms[command] + "\n"
		}
		if writeErr := writeText(c.Stderr, diagnostic); writeErr != nil {
			return writeErr
		}
		return Exit(2)
	}
	options, err := parseTextSearch(c.Args, ripgrep)
	if err != nil {
		return failure(err)
	}
	if options.help {
		return writeText(c.Stdout, rgUsage)
	}
	if options.typeList {
		return writeText(c.Stdout, ripgrepTypes)
	}
	flags := options.flags
	var searchFailure error
	options.ignoreDiagnostic = func(message string, parent bool) error {
		// A malformed parent is a traversal error. An invalid rule in an
		// ignore file reached during the walk is only a warning.
		if parent {
			searchFailure = Exit(2)
		}
		if flags['s'] || !parent && options.noIgnoreMessages {
			return nil
		}
		return writeText(c.Stderr, "rg: "+message+"\n")
	}
	if err := options.loadIgnoreFiles(ctx, c); err != nil {
		return failure(err)
	}
	var rawPatterns []string
	var patternStdin bool
	if !options.files {
		rawPatterns, patternStdin, err = options.loadPatterns(ctx, c, ripgrep)
		if err != nil {
			return failure(err)
		}
		if len(rawPatterns) == 0 && (ripgrep || !flags['v']) {
			return Exit(1)
		}
	}
	nameEnd := "\n"
	if flags['0'] {
		nameEnd = "\x00"
	}
	without := flags['L'] && !flags['q']
	countMatches := ripgrep && flags['c'] && (options.countMatches || flags['o']) && !flags['v']
	needPositions := ((flags['o'] || options.column || options.vimgrep) && !flags['c'] || countMatches) && !flags['v'] && !flags['q'] && !flags['l'] && !without
	var expressions []string
	utf8Locale := true
	if options.files {
		// A file listing has no pattern and never reads candidate contents.
	} else if ripgrep {
		pattern, err := ripgrepPattern(rawPatterns, flags['F'], flags['U'], flags['a'])
		if err != nil {
			return failure(err)
		}
		expressions = append(expressions, pattern)
	} else {
		if c.FS != nil && c.FS.State != nil {
			utf8Locale = usesUTF8Locale(c.FS.State.Env)
		}
		var warnings []string
		dialect := posixDialect{
			extended: flags['E'], gnuGrep: true,
			byteMode: !utf8Locale, unicodeClasses: utf8Locale, ignoreCase: flags['i'],
			backreferenceHint: "Use grep -F for literal text",
			warning:           func(message string) { warnings = append(warnings, message) },
		}
		for _, argument := range rawPatterns {
			for pattern := range strings.SplitSeq(argument, "\n") {
				if flags['F'] {
					pattern = posixFixedPattern(pattern, utf8Locale, flags['i'])
				} else {
					var err error
					raw := pattern
					if pattern, err = translatePOSIX(pattern, dialect); err != nil {
						return failure(grepSyntaxError(raw, err))
					}
				}
				expressions = append(expressions, pattern)
			}
		}
		for _, warning := range warnings {
			if err := writeText(c.Stderr, "grep: warning: "+warning+"\n"); err != nil {
				return err
			}
		}
	}
	// A single alternation chooses the earliest, longest POSIX match
	// across all -e patterns before advancing, including overlapping ones.
	if needPositions && len(expressions) > 1 {
		expressions = []string{strings.Join(expressions, "|")}
	}
	var patterns []*lineRegexp
	for _, pattern := range expressions {
		if flags['x'] {
			pattern = "^(?:" + pattern + ")$"
		} else if flags['w'] && (needPositions || flags['U']) {
			pattern = wordMarker(previousNonWordAssertion, 0) + "(?:" + pattern + ")" + wordMarker(nextNonWordAssertion, 0)
		} else if flags['w'] {
			word := "[:alnum:]_"
			if ripgrep {
				word = ripgrepWordClass
			} else if utf8Locale {
				word = `\p{L}\p{Nd}_`
			}
			delimiter := "[^" + word + "]"
			pattern = "(?:^|" + delimiter + ")(?:" + pattern + ")(?:$|" + delimiter + ")"
		}
		var compiled *lineRegexp
		if ripgrep {
			if flags['i'] {
				pattern = "(?i)" + pattern
			}
			if flags['U'] {
				pattern = "(?m)" + pattern
				if options.dotall {
					pattern = "(?s)" + pattern
				}
			}
			compiled, err = compileLineRegexpMode(pattern, unicodeWordRune, false, false, needPositions || flags['U'])
		} else if utf8Locale {
			compiled, err = compileLineRegexpMode(pattern, posixUnicodeWordRune, false, true, needPositions)
		} else {
			compiled, err = compileLineRegexpMode(pattern, asciiWordRune, true, false, needPositions)
		}
		if err != nil {
			if ripgrep {
				return failure(ripgrepSyntaxError(rawPatterns, err))
			}
			return failure(errors.New("Invalid regular expression"))
		}
		if needPositions && !ripgrep {
			compiled.Longest()
		}
		patterns = append(patterns, compiled)
	}
	// Skip a file only if every match requires a literal prefix absent
	// from its bytes. U+FFFD can match malformed UTF-8. An inverted
	// search or --include-zero still needs to process a nonmatch.
	var literal []byte
	if ripgrep && !options.files && !flags['v'] && !options.includeZero && !without {
		prefix, _ := patterns[0].re.LiteralPrefix()
		if !strings.ContainsRune(prefix, utf8.RuneError) {
			literal = []byte(prefix)
		}
	}
	multiline := flags['U'] && !options.files && patterns[0].needsWholeInput()
	paths := options.paths
	recursive := ripgrep || flags['r']
	if len(paths) == 0 && recursive && (!ripgrep || !c.HasStdin || options.files || patternStdin) {
		paths = []string{"."}
	}
	if len(paths) == 0 {
		paths = []string{"-"}
	}
	if options.maxCount == 0 {
		return Exit(1)
	}
	printedGroup, printedHeading := false, false
	matched := false
	searched := false
	var outputErr error
	writeResult := func(value string) error {
		outputErr = writeText(c.Stdout, value)
		return outputErr
	}
	selects := func(line []byte) bool {
		for _, pattern := range patterns {
			if pattern.Match(line) {
				return !flags['v']
			}
		}
		return flags['v']
	}
	// search reads one input. It returns stopTextSearch when -q has found a
	// match, which ends the whole search.
	search := func(name string, data []byte, prefix bool, mode binarySearch, streamed bool) error {
		searched = true
		var bom bool
		if ripgrep {
			var err error
			data, bom, err = options.encoding.decode(data)
			if err != nil {
				return fmt.Errorf("%s: Invalid or incomplete multibyte or wide character", name)
			}
		}
		if len(literal) != 0 && !bytes.Contains(data, literal) {
			return ctx.Err()
		}
		header := ""
		if !flags['h'] && (prefix || flags['H']) {
			header = name + ":"
			if flags['0'] {
				header = name + nameEnd
			}
		}
		output := writeResult
		if options.heading && header != "" && !flags['c'] && !flags['l'] && !without {
			output = headingOutput(output, name+nameEnd, &printedHeading)
			header = ""
			printedGroup = false
		}
		nul := -1
		if mode != binaryAsText {
			nul = bytes.IndexByte(data, 0)
		}
		if nul < 0 {
			mode = binaryAsText
		}
		count, selected := 0, 0
		found := func() (bool, error) {
			// GNU grep -L reports the ordinary match status. Ripgrep
			// --files-without-match succeeds when a name was emitted.
			if without {
				if !ripgrep {
					matched = true
				}
				return true, nil
			}
			matched = true
			selected++
			count++
			if flags['q'] {
				return true, stopTextSearch
			}
			if flags['l'] {
				return true, output(name + nameEnd)
			}
			return false, nil
		}
		finish := func() error {
			if without {
				if ripgrep {
					matched = true
				}
				return output(name + nameEnd)
			}
			if flags['c'] && !flags['q'] && !flags['l'] && (count != 0 || !ripgrep || options.includeZero) {
				return output(header + strconv.Itoa(count) + "\n")
			}
			return nil
		}
		if multiline {
			if mode == binaryQuit {
				return nil
			}
			report := found
			if mode == binaryConvert && !flags['c'] {
				report = func() (bool, error) {
					if stop, err := found(); stop || err != nil {
						return stop, err
					}
					prefix := ""
					if header != "" {
						prefix = name + ": "
					}
					return true, output(fmt.Sprintf("%sbinary file matches (found \"\\0\" byte around offset %d)\n", prefix, nul))
				}
			}
			stop, err := options.searchMultiline(ctx, patterns[0], data, header, &printedGroup, output, report)
			if stop || err != nil {
				return err
			}
			return finish()
		}
		if mode == binaryGrep {
			if flags['I'] {
				return finish()
			}
			for _, line := range splitSearchLines(data, "\n\x00") {
				if selected == options.maxCount {
					break
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				if !selects(line) {
					continue
				}
				if stop, err := found(); stop || err != nil {
					return err
				}
				if !flags['c'] {
					return writeText(c.Stderr, fmt.Sprintf("grep: %s: binary file matches\n", name))
				}
			}
			return finish()
		}
		// searchLines searches text lines and reports whether it printed one.
		searchLines := func(text []byte) (printed, stop bool, err error) {
			showContext := options.showContext && !flags['l'] && !flags['q'] && !flags['c']
			var around contextLines
			if showContext {
				around = options.contextLines(text, &printedGroup, header, output)
			}
			offset := 0
			for i, line := range splitSearchLines(text, "\n") {
				if err := ctx.Err(); err != nil {
					return printed, true, err
				}
				start := offset
				offset += len(line) + 1
				limited := selected == options.maxCount
				if limited && around.after == 0 {
					break
				}
				if limited && !ripgrep || !selects(line) {
					if around.after > 0 {
						around.after--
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
					if showContext {
						if err := around.before(ctx, i, start, options.before); err != nil {
							return printed, true, err
						}
						around.after = options.after
					}
				}
				if countMatches {
					count-- // count occurrences instead of the selected line
					if err := patterns[0].visitMatches(ctx, string(line), func(_, _ int) error { count++; return nil }); err != nil {
						return printed, true, err
					}
				}
				if flags['c'] {
					continue
				}
				if needPositions {
					wrote, err := options.printMatches(ctx, patterns[0], string(line), header, i, start, ripgrep, output)
					printed = printed || wrote
					if err != nil {
						return printed, true, err
					}
					continue
				}
				if flags['o'] && !ripgrep {
					continue // GNU grep selects inverted lines without printing their text.
				}
				printed = true
				if err := output(options.matchPrefix(header, i, -1, start) + string(line) + "\n"); err != nil {
					return printed, true, err
				}
			}
			return printed, false, nil
		}
		if mode == binaryAsText {
			if _, stop, err := searchLines(data); stop || err != nil {
				return err
			}
			return finish()
		}
		// ripgrep checks each buffer it reads for a NUL byte before it
		// searches that buffer. A stream (stdin, or a file found while
		// walking a directory) passes through a decoder that first sniffs
		// at most three bytes for a byte-order mark, so complete lines in
		// those bytes are searched as text before the NUL is seen. A named
		// file is memory-mapped on Linux and checked as a whole. AgentFS
		// treats the rest of each input as one buffer. When the sniffed
		// bytes were a byte-order mark there is no line before the check.
		early := 0
		if streamed && !bom && !(mode == binaryQuit && flags['c']) {
			head := data[:min(3, len(data))]
			if bytes.IndexByte(head, 0) < 0 {
				early = bytes.LastIndexByte(head, '\n') + 1
			}
		}
		printed, stop, err := searchLines(data[:early])
		if stop || err != nil {
			return err
		}
		notePrefix := ""
		if header != "" {
			notePrefix = name + ": "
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
		// A named input is searched with NUL as a line terminator, and the
		// first match is reported in place of the line.
		for _, line := range splitSearchLines(data[early:], "\n\x00") {
			if selected == options.maxCount {
				break
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if !selects(line) {
				continue
			}
			if stop, err := found(); stop || err != nil {
				return err
			}
			if !flags['c'] {
				return output(notePrefix + "binary file matches " + binaryNote)
			}
		}
		return finish()
	}
	inputMode := func(explicit bool) binarySearch {
		switch {
		case flags['a']:
			return binaryAsText
		case !ripgrep:
			return binaryGrep
		case explicit || options.binary:
			return binaryConvert
		}
		return binaryQuit
	}

	stdin := c.Stdin
	if stdin == nil {
		stdin = strings.NewReader("")
	}
	// A failed input sets status 2 but does not suppress later files.
	// Only -q may return success once a match has been found.
	unreadable := func(name string, single bool, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		searchFailure = Exit(2)
		if flags['s'] {
			return nil
		}
		diagnostic := searchDiagnostic(ripgrep, single, name, err)
		return writeText(c.Stderr, fmt.Sprintf("%s: %s\n", command, diagnostic))
	}
	readFile := func(name, displayName string, prefix, explicit bool) error {
		data, err := c.FS.ReadFile(ctx, name)
		if err != nil {
			return unreadable(displayName, false, err)
		}
		return search(displayName, data, prefix, inputMode(explicit), !explicit)
	}
	var prepareSearch func(context.Context, string) error
	prepareDir := func(name string) error {
		if flags['q'] {
			return nil
		}
		if prepareSearch == nil {
			prepareSearch = c.FS.SearchPreparation()
		}
		return prepareSearch(ctx, name)
	}
	walker := searchWalker{
		filesystem: c.FS, options: &options, ripgrep: ripgrep,
		prepare: prepareDir, unreadable: unreadable,
		loop: func(name, ancestor string) error {
			if ripgrep {
				searchFailure = Exit(2)
			}
			if flags['s'] {
				return nil
			}
			if ripgrep {
				if len(options.paths) == 0 && ancestor == "." {
					ancestor = "./"
				}
				return writeText(c.Stderr, fmt.Sprintf("rg: File system loop found: %s points to an ancestor %s\n", name, ancestor))
			}
			if len(options.paths) == 0 {
				name = strings.TrimPrefix(name, "./")
			}
			return writeText(c.Stderr, fmt.Sprintf("grep: %s: warning: recursive directory loop\n", name))
		},
		file: func(name, displayName string, depth int) error {
			if len(options.paths) == 0 {
				displayName = strings.TrimPrefix(displayName, "./")
			}
			if options.files {
				matched = true
				if flags['q'] {
					return stopTextSearch
				}
				return writeResult(displayName + nameEnd)
			}
			return readFile(name, displayName, len(paths) > 1 || depth > 0, depth == 0)
		},
	}
	for _, target := range paths {
		var searchErr error
		switch {
		case target == "-" && options.files:
			matched = true
			if flags['q'] {
				return nil
			}
			searchErr = writeResult("<stdin>" + nameEnd)
		case target == "-":
			name := "(standard input)"
			if ripgrep {
				name = "<stdin>"
			}
			data, err := io.ReadAll(io.LimitReader(textContextReader{ctx, stdin}, defaultIntermediateBytes+1))
			switch {
			case err != nil:
				searchErr = err
			case len(data) > defaultIntermediateBytes:
				searchErr = fmt.Errorf("standard input exceeds %d bytes. Save it to a file and search the file", defaultIntermediateBytes)
			default:
				searchErr = search(name, data, len(paths) > 1, inputMode(true), true)
			}
		case !recursive:
			resolved, entry, err := resolveTextPath(ctx, c.FS, target)
			if err != nil {
				searchErr = err
			} else if options.grepFilters.visible(target, entry.Mode.IsDir(), true) {
				searchErr = readFile(resolved, target, len(paths) > 1, true)
			}
		default:
			searchErr = walker.walk(ctx, target)
		}
		if searchErr == stopTextSearch {
			return nil
		}
		if outputErr != nil {
			return outputErr
		}
		if searchErr != nil {
			if target == "-" {
				return failure(searchErr)
			}
			if err := unreadable(target, len(paths) == 1, searchErr); err != nil {
				return err
			}
		}
	}
	if searchFailure != nil {
		return searchFailure
	}
	if ripgrep && !options.files && len(options.paths) == 0 && !searched {
		return failure(errors.New("No files were searched, which means ripgrep probably applied a filter you didn't expect.\nRunning with --debug will show why files are being skipped."))
	}
	if !matched {
		return Exit(1)
	}
	return nil
}
