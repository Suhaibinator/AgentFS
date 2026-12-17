package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"path"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Suhaibinator/AgentFS/internal/searchscope"
	"github.com/Suhaibinator/AgentFS/scm"
)

type textSearch struct {
	flags    map[byte]bool
	patterns []string
	paths    []string
	hidden   bool
	noIgnore bool
	help     bool
}

func parseTextSearch(args []string, ripgrep bool) (textSearch, error) {
	options := textSearch{flags: make(map[byte]bool)}
	var operands []string
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			operands = append(operands, arg)
			continue
		}
		switch arg {
		case "--":
			operands = append(operands, args...)
			goto parsed
		case "--no-messages":
			arg = "-s"
			if ripgrep {
				options.flags['s'] = true
				continue
			}
		case "--hidden":
			if !ripgrep {
				return options, usageErrorf("unsupported option %s", arg)
			}
			options.hidden = true
			continue
		case "--no-ignore":
			if !ripgrep {
				return options, fmt.Errorf("unsupported option %s", arg)
			}
			options.noIgnore = true
			continue
		case "--help":
			if !ripgrep {
				return options, usageErrorf("unsupported option %s", arg)
			}
			options.help = true
			continue
		case "--multiline", "--multiline-dotall":
			if ripgrep {
				return options, errors.New("multiline search is unsupported. Use multiple -e PATTERN options to search for alternatives on individual lines")
			}
		case "--line-number":
			arg = "-n"
		case "--ignore-case":
			arg = "-i"
		case "--case-sensitive":
			if ripgrep {
				arg = "-s"
			}
		case "--regexp":
			arg = "-e"
		case "--fixed-strings":
			arg = "-F"
		case "--text":
			arg = "-a"
		case "--invert-match":
			arg = "-v"
		case "--only-matching":
			arg = "-o"
		case "--count":
			arg = "-c"
		case "--files-with-matches":
			arg = "-l"
		case "--quiet":
			arg = "-q"
		case "--with-filename":
			arg = "-H"
		case "--no-filename":
			if ripgrep {
				arg = "-I"
			} else {
				arg = "-h"
			}
		case "--word-regexp":
			arg = "-w"
		case "--line-regexp":
			arg = "-x"
		}
		if pattern, ok := strings.CutPrefix(arg, "--regexp="); ok {
			options.patterns = append(options.patterns, pattern)
			continue
		}
		for i := 1; i < len(arg); i++ {
			flag := arg[i]
			if flag == 'e' {
				pattern := arg[i+1:]
				if i+1 == len(arg) {
					if len(args) == 0 {
						if ripgrep {
							return options, errors.New("missing value for flag -e: missing argument for option '-e'")
						}
						return options, fmt.Errorf("option requires an argument -- 'e'\n%s", grepUsage)
					}
					pattern = args[0]
					args = args[1:]
				}
				options.patterns = append(options.patterns, pattern)
				break
			}
			allowed := "aniFvclqHhxw"
			if ripgrep {
				allowed += "IsU"
			} else {
				allowed += "rREos"
			}
			if !strings.ContainsRune(allowed, rune(flag)) {
				if ripgrep {
					if flag == '-' {
						return options, fmt.Errorf("unrecognized flag %s", arg)
					}
					return options, fmt.Errorf("unrecognized flag -%c", flag)
				}
				if flag == '-' {
					return options, fmt.Errorf("unrecognized option '%s'\n%s", arg, grepUsage)
				}
				return options, fmt.Errorf("invalid option -- '%c'\n%s", flag, grepUsage)
			}
			if !ripgrep && flag == 'R' {
				return options, errors.New("following symbolic links during recursion is unsupported. Use grep -r PATTERN PATH or pass explicit file paths")
			}
			if ripgrep {
				switch flag {
				case 'U':
					return options, errors.New("multiline search is unsupported. Use multiple -e PATTERN options to search for alternatives on individual lines")
				case 'h':
					options.help = true
					continue
				case 'I':
					flag = 'h'
				case 's':
					delete(options.flags, 'i')
					continue
				}
			}
			switch flag {
			case 'H':
				delete(options.flags, 'h')
			case 'h':
				delete(options.flags, 'H')
			case 'c':
				if ripgrep {
					delete(options.flags, 'l')
				}
			case 'l':
				if ripgrep {
					delete(options.flags, 'c')
				}
			}
			options.flags[flag] = true
		}
	}
parsed:
	if !ripgrep && options.flags['F'] && options.flags['E'] {
		return options, errors.New("conflicting matcher options -F and -E. Use grep -F for fixed strings or grep -E for extended regular expressions")
	}
	if options.help {
		return options, nil
	}
	if len(options.patterns) == 0 {
		if len(operands) == 0 {
			if ripgrep {
				return options, errors.New("ripgrep requires at least one pattern to execute a search")
			}
			return options, errors.New(grepUsage)
		}
		options.patterns = []string{operands[0]}
		operands = operands[1:]
	}
	options.paths = operands
	return options, nil
}

func grepCommand(ctx context.Context, c *Call) error {
	return runTextSearch(ctx, c, false)
}

func rgCommand(ctx context.Context, c *Call) error {
	return runTextSearch(ctx, c, true)
}

const grepUsage = "Usage: grep [OPTION]... PATTERNS [FILE]...\nTry 'grep --help' for more information."

var stopTextSearch = errors.New("search finished")

var unsupportedRipgrepMultiline = errors.New("the regex contains a literal newline. Use multiple -e PATTERN options to search for alternatives on individual lines")

var utf8ByteOrderMark = []byte{0xef, 0xbb, 0xbf}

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

  -e, --regexp PATTERN     Add a search pattern
  -F, --fixed-strings      Match literal strings
  -a, --text               Search text containing NUL bytes
  -i, --ignore-case        Ignore case
  -s, --case-sensitive     Match case (default)
  -v, --invert-match       Select lines that do not match
  -w, --word-regexp        Match whole words
  -x, --line-regexp        Match whole lines
  -n, --line-number        Show line numbers
  -c, --count              Count matching lines
  -l, --files-with-matches Show matching file names
  -q, --quiet              Report matches through exit status
  -H, --with-filename      Prefix matches with the file name
  -I, --no-filename        Suppress file name prefixes
      --hidden             Include hidden files and directories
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
	flags := options.flags
	needPositions := flags['o'] && !flags['v'] && !flags['q'] && !flags['l'] && !flags['c']
	var expressions []string
	utf8Locale := true
	if ripgrep {
		pattern, err := ripgrepPattern(options.patterns, flags['F'])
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
		for _, argument := range options.patterns {
			for pattern := range strings.SplitSeq(argument, "\n") {
				if flags['F'] {
					pattern = posixFixedPattern(pattern, utf8Locale, flags['i'])
				} else {
					var err error
					if pattern, err = translatePOSIX(pattern, dialect); err != nil {
						return failure(err)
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
		} else if flags['w'] && needPositions {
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
			compiled, err = compileLineRegexp(pattern, unicodeWordRune)
		} else if utf8Locale {
			compiled, err = compileLineRegexpMode(pattern, posixUnicodeWordRune, false, true, needPositions)
		} else {
			compiled, err = compileLineRegexpMode(pattern, asciiWordRune, true, false, needPositions)
		}
		if err != nil {
			return failure(err)
		}
		if needPositions {
			compiled.Longest()
		}
		patterns = append(patterns, compiled)
	}
	// A single case-sensitive rg -F pattern must occur verbatim, except
	// that a regexp can match U+FFFD on malformed UTF-8. Unlike grep -c,
	// rg -c prints nothing when the file has no matches.
	var literal []byte
	if ripgrep && flags['F'] && !flags['i'] && !flags['v'] && len(options.patterns) == 1 &&
		!strings.ContainsRune(options.patterns[0], utf8.RuneError) {
		literal = []byte(options.patterns[0])
	}
	paths := options.paths
	recursive := ripgrep || flags['r']
	if len(paths) == 0 && recursive && (!ripgrep || !c.HasStdin) {
		paths = []string{"."}
	}
	if len(paths) == 0 {
		paths = []string{"-"}
	}
	matched := false
	searched := false
	var outputErr error
	output := func(value string) error {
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
		if len(literal) != 0 && !bytes.Contains(data, literal) {
			return ctx.Err()
		}
		header := ""
		if !flags['h'] && (prefix || flags['H']) {
			header = name + ":"
		}
		// ripgrep sniffs a byte-order mark and drops a UTF-8 one before
		// it searches, so line 1 starts after the mark. GNU grep keeps it.
		bom := ripgrep && bytes.HasPrefix(data, utf8ByteOrderMark)
		if bom {
			data = data[len(utf8ByteOrderMark):]
		}
		nul := -1
		if mode != binaryAsText {
			nul = bytes.IndexByte(data, 0)
		}
		if nul < 0 {
			mode = binaryAsText
		}
		count := 0
		found := func() (bool, error) {
			matched = true
			count++
			if flags['q'] {
				return true, stopTextSearch
			}
			if flags['l'] {
				return true, output(name + "\n")
			}
			return false, nil
		}
		finish := func() error {
			if flags['c'] && !flags['q'] && !flags['l'] && (count != 0 || !ripgrep) {
				return output(header + strconv.Itoa(count) + "\n")
			}
			return nil
		}
		if mode == binaryGrep {
			for _, line := range splitSearchLines(data, "\n\x00") {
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
			for i, line := range splitSearchLines(text, "\n") {
				if err := ctx.Err(); err != nil {
					return printed, true, err
				}
				if !selects(line) {
					continue
				}
				if stop, err := found(); stop || err != nil {
					return printed, true, err
				}
				if flags['c'] {
					continue
				}
				prefix := header
				if flags['n'] {
					prefix += strconv.Itoa(i+1) + ":"
				}
				if needPositions {
					lineText := string(line)
					err := patterns[0].visitMatches(ctx, lineText, func(start, end int) error {
						if start == end {
							return nil
						}
						printed = true
						return output(prefix + lineText[start:end] + "\n")
					})
					if err != nil {
						return printed, true, err
					}
					continue
				}
				if flags['o'] {
					continue // GNU grep selects inverted lines without printing their text.
				}
				printed = true
				if err := output(prefix + string(line) + "\n"); err != nil {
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
		case explicit:
			return binaryConvert
		}
		return binaryQuit
	}

	stdin := c.Stdin
	if stdin == nil {
		stdin = strings.NewReader("")
	}
	var searchFailure error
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
	skipHidden := func(name string, depth int) bool {
		return ripgrep && !options.hidden && depth > 0 && strings.HasPrefix(path.Base(name), ".")
	}
	checkIgnores := ripgrep && !options.noIgnore
	for _, target := range paths {
		var searchErr error
		switch {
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
			searchErr = readFile(target, target, len(paths) > 1, true)
		default:
			readDir := c.FS.ReadDir
			if checkIgnores {
				readDir = ripgrepIgnoreReadDir(c.FS, target)
			}
			// ripgrep extends the operand as spelled. GNU grep walks with
			// fts, which drops trailing slashes from "dir//" first.
			root := target
			if trimmed := strings.TrimRight(target, "/"); !ripgrep && trimmed != "" {
				root = trimmed
			}
			searchErr = walkPathWithReadDir(ctx, c.FS, root, func(name string, entry scm.Entry, depth int) error {
				if skipHidden(name, depth) {
					if entry.Mode.IsDir() {
						return fs.SkipDir
					}
					return nil
				}
				if entry.Mode.IsDir() {
					return prepareDir(name)
				}
				if depth > 0 && !entry.Mode.IsRegular() {
					return nil
				}
				// Without an operand, ripgrep and GNU grep search "." but
				// name files relative to it.
				displayName := name
				if len(options.paths) == 0 {
					displayName = strings.TrimPrefix(name, "./")
				}
				return readFile(name, displayName, len(paths) > 1 || depth > 0, depth == 0)
			}, readDir)
		}
		if searchErr == stopTextSearch {
			return nil
		}
		if outputErr != nil {
			return outputErr
		}
		if searchErr != nil {
			if ignoreErr, ok := errors.AsType[*ripgrepIgnoreError](searchErr); ok {
				return failure(ignoreErr)
			}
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
	if ripgrep && len(options.paths) == 0 && !searched {
		return failure(errors.New("No files were searched, which means ripgrep probably applied a filter you didn't expect.\nRunning with --debug will show why files are being skipped."))
	}
	if !matched {
		return Exit(1)
	}
	return nil
}
