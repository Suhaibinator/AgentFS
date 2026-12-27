package shell

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"syscall"
	"time"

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

const rgUsage = `Usage: rg [OPTIONS] PATTERN [PATH ...]
       rg [OPTIONS] -e PATTERN ... [PATH ...]

      --files              List candidate file paths
      --type-add SPEC      Add a file type definition
      --type-clear TYPE    Clear a file type definition
      --crlf               Treat CRLF as a line terminator
      --trim               Remove initial ASCII whitespace in output
      --sort KEY           Sort by path or modified time
      --sortr KEY          Sort in reverse order
  -M, --max-columns N      Omit long lines
      --max-columns-preview  Show the beginning of omitted lines
      --max-filesize SIZE  Skip larger files during recursive traversal
      --null-data          Search NUL-delimited records
      --passthru           Print nonmatches as context
  -g, --glob GLOB          Include or exclude paths
  -t, --type TYPE          Include a file type (-T to exclude)
  -L, --follow             Follow symbolic links
  -d, --max-depth N        Limit directory descent
  -E, --encoding LABEL     Decode input using a specified encoding
      --no-unicode         Search bytes using ASCII character classes
  -f, --file FILE          Read patterns from a file or stdin
  -e, --regexp PATTERN     Add a search pattern
  -F, --fixed-strings      Match literal strings
  -a, --text               Search text containing NUL bytes
  -r, --replace TEXT      Replace matches in the output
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
      --color WHEN         Set color to auto, never, always or ansi
      --colors SPEC        Set path, line, column or match styling
  -p, --pretty             Enable colors, headings and line numbers
      --column             Show one-based byte columns
      --vimgrep            Print a location for each match
      --heading            Group results under file names
      --path-separator SEP Set the displayed path separator
      --field-match-separator SEP   Separate fields on matching lines
      --field-context-separator SEP Separate fields on context lines
  -n, --line-number        Show line numbers
  -N, --no-line-number     Suppress line numbers
      --json               Write JSON Lines with matches and search statistics
      --stats              Report search statistics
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

// A single -e argument can contain multiple newline-separated patterns.
// An empty -f file contributes no patterns, unlike a file of blank lines.
func onlyEmptyGrepPatterns(patterns []string) bool {
	for _, pattern := range patterns {
		if strings.Trim(pattern, "\n") != "" {
			return false
		}
	}
	return len(patterns) > 0
}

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
	if err := options.resolveTypes(); err != nil {
		return failure(err)
	}
	if options.typeList {
		return writeText(c.Stdout, options.typeListing())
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
	without := flags['L'] && !flags['q']
	var rawPatterns []string
	var patternStdin bool
	if !options.files {
		rawPatterns, patternStdin, err = options.loadPatterns(ctx, c, ripgrep)
		if err != nil {
			return failure(err)
		}
		noMatches := len(rawPatterns) == 0
		if !ripgrep && flags['v'] {
			noMatches = !flags['w'] && !flags['x'] && onlyEmptyGrepPatterns(rawPatterns)
		}
		if noMatches {
			options.maxCount = 0
		}
		// Only GNU grep -L still needs to open inputs and list their
		// names when no lines can be selected.
		if options.maxCount == 0 && (ripgrep || !without) {
			return Exit(1)
		}
	}
	nameEnd := "\n"
	if ripgrep && !options.files {
		nameEnd = options.outputEnd()
	}
	if flags['0'] {
		nameEnd = "\x00"
	}
	countMatches := ripgrep && flags['c'] && (options.countMatches || flags['o']) && !flags['v']
	// Ripgrep includes the number of hidden matches in long-line previews
	// when --stats is collecting match positions.
	showPositions := flags['o'] || options.column || options.vimgrep || options.colorMatches() || options.template != nil ||
		options.stats && !options.json && options.maxColumns > 0
	needPositions := (showPositions && !flags['c'] || countMatches) && !flags['v'] && !flags['q'] && !flags['l'] && !without
	contextPositions := options.showContext && (ripgrep && showPositions || flags['o'] && flags['v'])
	patterns, err := options.compilePatterns(c, rawPatterns, ripgrep, needPositions || options.stats || contextPositions)
	if err != nil {
		return failure(err)
	}
	if !options.files && options.template != nil && (needPositions || ripgrep && options.showContext) {
		options.replacement = patterns[0].replacement(*options.template)
	}
	// Skip a file only if every match requires a literal prefix absent
	// from its decoded bytes. An inverted search or --include-zero
	// still needs to process a nonmatch.
	var literal []byte
	if ripgrep && !options.files && !options.byteMode && !options.stats && !flags['v'] && !options.includeZero && !options.passthru && !without {
		prefix, _ := patterns[0].re.LiteralPrefix()
		literal = []byte(prefix)
	}
	multiline := flags['U'] && !options.files && patterns[0].needsWholeInput(rune(options.recordEnd[0]))
	paths := options.paths
	recursive := ripgrep || flags['r']
	// Ripgrep searches the working tree if stdin is a directory, unless
	// the user explicitly selects stdin with a "-" operand.
	_, directoryStdin := c.Stdin.(directoryInput)
	if len(paths) == 0 && recursive && (!ripgrep || !c.HasStdin || directoryStdin || options.files || patternStdin) {
		paths = []string{"."}
	}
	if len(paths) == 0 {
		paths = []string{"-"}
	}
	// Other pipeline stages may edit the workspace while a search waits
	// on a pipe. Only reuse directory indexes during an uninterrupted walk.
	inPipeline := c.shell != nil && c.shell.budget.running != nil
	stdinOnly := len(paths) == 1 && paths[0] == "-"
	if recursive && !inPipeline && !stdinOnly && c.FS != nil {
		search := *c
		search.FS = c.FS.WithSearchIndex()
		c = &search
	}
	run := searchRun{
		call: c, options: &options, ripgrep: ripgrep,
		patterns: patterns, literal: literal, multiline: multiline,
		nameEnd: nameEnd, without: without, needPositions: needPositions, countMatches: countMatches,
	}
	if options.stats && !options.files {
		run.started = time.Now()
		run.stats = new(searchStats)
	}
	stdin := c.Stdin
	if stdin == nil {
		stdin = strings.NewReader("")
	}
	// A failed input sets status 2 but does not suppress later files.
	// Only -q may return success once a match has been found.
	inputFailure := func(diagnostic error) error {
		searchFailure = Exit(2)
		if flags['s'] {
			return nil
		}
		if !ripgrep {
			return reportTextOperand(c, command, diagnostic)
		}
		return writeText(c.Stderr, fmt.Sprintf("%s: %s\n", command, diagnostic))
	}
	unreadable := func(name string, single bool, err error) error {
		if run.outputErr != nil {
			return run.outputErr
		}
		if isLimitError(err) {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return inputFailure(searchDiagnostic(ripgrep, single, name, err))
	}
	directoryError := func(name string, prefix bool, err error) error {
		if err := unreadable(name, false, err); err != nil || ripgrep {
			return err
		}
		// GNU grep opened the input before the read failed. Its -c and
		// -L output still includes this input with zero matches.
		return run.search(ctx, name, nil, prefix, true, true, nil, nil)
	}
	output := outputRedirect(c.Stdout)
	// GNU grep checks input identity before consuming any bytes, except
	// for summary modes and match limits of one or less.
	rejectOutput := output != nil && !ripgrep && options.maxCount > 1 && !flags['q'] && !flags['c'] && !flags['l'] && !without
	outputConflict := func(name string) error {
		return inputFailure(fmt.Errorf("%s: input file is also the output", name))
	}
	readFile := func(name, displayName string, prefix, explicit bool) error {
		// Compare resolved paths so a followed link or a renamed redirect
		// still refers to the same file.
		var shared *redirectFile
		if output != nil && c.FS.Abs(name) == output.file.path {
			if rejectOutput {
				return outputConflict(displayName)
			}
			if !ripgrep {
				shared = output.file
			}
			// Ripgrep excludes its open stdout only during content walks.
			if ripgrep && !options.files && !explicit {
				return nil
			}
		}
		// VFS entries need not carry a size. Use the effective bytes before
		// decoding, including for private edits and --files with a limit.
		limited := !explicit && options.maxFileSize != nil
		var data []byte
		if !options.files || limited {
			var err error
			data, err = c.FS.ReadFile(ctx, name)
			if errors.Is(err, syscall.EISDIR) {
				return directoryError(displayName, prefix, err)
			}
			if err != nil {
				return unreadable(displayName, false, err)
			}
			if limited && uint64(len(data)) > *options.maxFileSize {
				return nil
			}
		}
		if options.files {
			run.matched = true
			if flags['q'] {
				return stopTextSearch
			}
			return run.writeResult(options.style(pathStyle, options.displayPath(displayName)) + nameEnd)
		}
		// With a regular file, ripgrep can inspect the bytes directly or
		// stream them via its decoder. Stdin is always a stream.
		streamed := !explicit
		if options.mmap != nil {
			streamed = !*options.mmap
		}
		return run.search(ctx, displayName, data, prefix, explicit, streamed, nil, shared)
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
			return reportTextOperand(c, "grep", fmt.Errorf("%s: warning: recursive directory loop", name))
		},
		file: func(name, displayName string, depth int) error {
			if name == "" {
				if options.files {
					run.matched = true
					if flags['q'] {
						return stopTextSearch
					}
					return run.writeResult(options.style(pathStyle, options.displayPath(displayName)) + nameEnd)
				}
				var shared *redirectFile
				if !ripgrep {
					displayName = "(standard input)"
					if input, ok := stdin.(*fileInput); ok && output != nil && input.file == output.file {
						if rejectOutput {
							return outputConflict(displayName)
						}
						shared = input.file
					}
				}
				data, err := io.ReadAll(io.LimitReader(textContextReader{ctx, stdin}, defaultIntermediateBytes+1))
				if errors.Is(err, syscall.EISDIR) {
					return directoryError(displayName, len(paths) > 1, err)
				}
				if err != nil {
					return err
				}
				if len(data) > defaultIntermediateBytes {
					return fmt.Errorf("standard input exceeds %d bytes. Save it to a file and search the file", defaultIntermediateBytes)
				}
				return run.search(ctx, displayName, data, len(paths) > 1, true, true, stdin, shared)
			}
			if len(options.paths) == 0 {
				displayName = strings.TrimPrefix(displayName, "./")
			}
			return readFile(name, displayName, len(paths) > 1 || depth > 0, depth == 0)
		},
	}
	if err := walker.walkAll(ctx, paths); err != nil {
		if err == stopTextSearch {
			return nil
		}
		if run.outputErr != nil {
			return run.outputErr
		}
		if isLimitError(err) {
			return err
		}
		return failure(err)
	}
	if run.stats != nil {
		if err := run.summary(); err != nil {
			return err
		}
	}
	if searchFailure != nil {
		return searchFailure
	}
	if ripgrep && !options.files && len(options.paths) == 0 && !run.searched {
		return failure(errors.New("No files were searched, which means ripgrep probably applied a filter you didn't expect.\nRunning with --debug will show why files are being skipped."))
	}
	if !run.matched {
		return Exit(1)
	}
	return nil
}
