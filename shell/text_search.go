package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"strconv"
	"strings"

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
						return options, usageErrorf("-e requires a pattern")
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
				allowed += "rRE"
			}
			if !strings.ContainsRune(allowed, rune(flag)) {
				return options, usageErrorf("unsupported option %s", arg)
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
			return options, usageErrorf("expected a pattern")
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

var stopTextSearch = errors.New("search finished")

var binarySearchInput = errors.New("input contains a NUL byte")

// Search streams can already have produced output when a later read finds NUL.
type searchTextReader struct {
	io.Reader
	foundNUL bool
}

func (r *searchTextReader) Read(p []byte) (int, error) {
	if r.foundNUL {
		return 0, binarySearchInput
	}
	n, err := r.Reader.Read(p)
	if nul := bytes.IndexByte(p[:n], 0); nul >= 0 {
		// Leave the incomplete line containing NUL out of the matches.
		r.foundNUL = true
		return bytes.LastIndexByte(p[:nul], '\n') + 1, binarySearchInput
	}
	return n, err
}

func (r *searchTextReader) finish(ctx context.Context) error {
	remainder := textContextReader{ctx, r}
	switch r.Reader.(type) {
	case *bytes.Reader, *strings.Reader:
		// The shell supplies finite readers for pipelines and redirections.
		_, err := io.Copy(io.Discard, remainder)
		return err
	default:
		// Registered commands can also be called with an arbitrary reader.
		n, err := io.CopyN(io.Discard, remainder, defaultIntermediateBytes+1)
		if n > defaultIntermediateBytes {
			return errors.New("remaining input exceeded the NUL validation limit. Use -a or --text to search it as text")
		}
		if err == io.EOF {
			return nil
		}
		return err
	}
}

var unsupportedRipgrepMultiline = errors.New("the regex contains a literal newline. Use multiple -e PATTERN options to search for alternatives on individual lines")

func checkGrepEscapes(pattern string) error {
	for i := 0; i+1 < len(pattern); i++ {
		if pattern[i] == '\\' {
			i++
			if pattern[i] >= '0' && pattern[i] <= '9' {
				return errors.New("regex backreferences and octal escapes are unsupported. Use grep -F for literal text")
			}
		}
	}
	return nil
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
	command := "grep"
	if ripgrep {
		command = "rg"
	}
	failure := func(err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var usage usageError
		diagnostic := fmt.Sprintf("%s: %s\n", command, err)
		if errors.As(err, &usage) {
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
	var expressions []string
	if ripgrep {
		pattern, err := ripgrepPattern(options.patterns, flags['F'])
		if err != nil {
			return failure(err)
		}
		expressions = append(expressions, pattern)
	} else {
		for _, argument := range options.patterns {
			for _, pattern := range strings.Split(argument, "\n") {
				if flags['F'] {
					pattern = regexp.QuoteMeta(pattern)
				} else {
					if err := checkGrepEscapes(pattern); err != nil {
						return failure(err)
					}
					if !flags['E'] {
						pattern = basicRegexp(pattern)
					}
				}
				expressions = append(expressions, pattern)
			}
		}
	}
	var patterns []*regexp.Regexp
	for _, pattern := range expressions {
		if flags['x'] {
			pattern = "^(?:" + pattern + ")$"
		} else if flags['w'] {
			word := "[:alnum:]_"
			if ripgrep {
				word = ripgrepWordClass
			}
			delimiter := "[^" + word + "]"
			pattern = "(?:^|" + delimiter + ")(?:" + pattern + ")(?:$|" + delimiter + ")"
		}
		if flags['i'] {
			pattern = "(?i)" + pattern
		}
		compiled, err := regexp.Compile(pattern)
		if err != nil {
			return failure(err)
		}
		patterns = append(patterns, compiled)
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
	binaryFound := false
	reportBinary := func(name string) error {
		binaryFound = true
		return writeText(c.Stderr, fmt.Sprintf("%s: %s: %s. Use -a or --text to search it as text\n", command, name, binarySearchInput))
	}
	var outputErr error
	output := func(value string) error {
		outputErr = writeText(c.Stdout, value)
		return outputErr
	}
	search := func(name string, r io.Reader, prefix, checkStream bool) error {
		var checked *searchTextReader
		if checkStream {
			checked = &searchTextReader{Reader: r}
			r = checked
		}
		lineNumber, count := 0, 0
		header := ""
		if !flags['h'] && (prefix || flags['H']) {
			header = name + ":"
		}
		err := textLines(ctx, r, func(line string) error {
			if checked != nil && checked.foundNUL && !strings.HasSuffix(line, "\n") {
				return nil
			}
			lineNumber++
			content := strings.TrimSuffix(line, "\n")
			match := false
			for _, pattern := range patterns {
				if pattern.MatchString(content) {
					match = true
					break
				}
			}
			if match == flags['v'] {
				return nil
			}
			matched = true
			count++
			if flags['q'] || flags['l'] {
				return stopTextSearch
			}
			if flags['c'] {
				return nil
			}
			prefix := header
			if flags['n'] {
				prefix += strconv.Itoa(lineNumber) + ":"
			}
			return output(prefix + content + "\n")
		})
		if err == stopTextSearch && checked != nil {
			// Bytes already buffered by textLines were checked at read time.
			if drainErr := checked.finish(ctx); drainErr != nil {
				err = drainErr
			}
		}
		if errors.Is(err, binarySearchInput) {
			outputErr = reportBinary(name)
			return outputErr
		}
		if err == stopTextSearch && !flags['q'] {
			return output(name + "\n")
		}
		if err == nil && flags['c'] && !flags['q'] && !flags['l'] && (count != 0 || !ripgrep) {
			return output(header + strconv.Itoa(count) + "\n")
		}
		return err
	}

	stdin := c.Stdin
	if stdin == nil {
		stdin = strings.NewReader("")
	}
	readFile := func(name, displayName string, prefix bool) error {
		data, err := c.FS.ReadFile(ctx, name)
		if err != nil {
			return err
		}
		if !flags['a'] && bytes.IndexByte(data, 0) >= 0 {
			outputErr = reportBinary(displayName)
			return outputErr
		}
		return search(displayName, bytes.NewReader(data), prefix, false)
	}
	var searchFailure error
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
			searchErr = search(name, stdin, len(paths) > 1, !flags['a'])
		case !recursive:
			searchErr = readFile(target, target, len(paths) > 1)
		default:
			readDir := c.FS.ReadDir
			if checkIgnores {
				readDir = ripgrepIgnoreReadDir(c.FS, target)
			}
			searchErr = walkPathWithReadDir(ctx, c.FS, target, func(name string, entry scm.Entry, depth int) error {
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
				displayName := name
				if len(options.paths) == 0 && ripgrep {
					displayName = strings.TrimPrefix(name, "./")
				}
				return readFile(name, displayName, len(paths) > 1 || depth > 0)
			}, readDir)
		}
		if searchErr == stopTextSearch {
			if binaryFound {
				return Exit(2)
			}
			return nil
		}
		if outputErr != nil {
			return outputErr
		}
		if searchErr != nil {
			var ignoreErr *ripgrepIgnoreError
			if errors.As(searchErr, &ignoreErr) {
				return failure(ignoreErr)
			}
			searchFailure = failure(searchErr)
			if !errors.Is(searchFailure, Exit(2)) {
				return searchFailure
			}
		}
	}
	if binaryFound {
		return Exit(2)
	}
	if searchFailure != nil {
		return searchFailure
	}
	if !matched {
		return Exit(1)
	}
	return nil
}
