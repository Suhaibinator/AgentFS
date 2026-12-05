package shell

import (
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
				return options, fmt.Errorf("unsupported option %s", arg)
			}
			options.hidden = true
			continue
		case "--line-number":
			arg = "-n"
		case "--ignore-case":
			arg = "-i"
		case "--fixed-strings":
			arg = "-F"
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
			arg = "-h"
		case "--word-regexp":
			arg = "-w"
		case "--line-regexp":
			arg = "-x"
		}
		for i := 1; i < len(arg); i++ {
			flag := arg[i]
			if flag == 'e' {
				pattern := arg[i+1:]
				if i+1 == len(arg) {
					if len(args) == 0 {
						return options, errors.New("-e requires a pattern")
					}
					pattern = args[0]
					args = args[1:]
				}
				options.patterns = append(options.patterns, pattern)
				break
			}
			allowed := "niFvclqHhxw"
			if ripgrep {
				allowed += "I"
			} else {
				allowed += "rRE"
			}
			if !strings.ContainsRune(allowed, rune(flag)) {
				return options, fmt.Errorf("unsupported option %s", arg)
			}
			if flag == 'I' {
				flag = 'h'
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
	if len(options.patterns) == 0 {
		if len(operands) == 0 {
			return options, errors.New("expected a pattern")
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
		if writeErr := writeText(c.Stderr, fmt.Sprintf("%s: %s\n", command, err)); writeErr != nil {
			return writeErr
		}
		return Exit(2)
	}
	options, err := parseTextSearch(c.Args, ripgrep)
	if err != nil {
		return failure(err)
	}
	flags := options.flags
	var patterns []*regexp.Regexp
	for _, argument := range options.patterns {
		if ripgrep && strings.ContainsRune(argument, '\n') {
			return failure(errors.New("a search pattern cannot contain a newline"))
		}
		for _, pattern := range strings.Split(argument, "\n") {
			if flags['F'] {
				pattern = regexp.QuoteMeta(pattern)
			} else if !ripgrep && !flags['E'] {
				pattern = basicRegexp(pattern)
			}
			if flags['x'] {
				pattern = "^(?:" + pattern + ")$"
			} else if flags['w'] {
				word := "[:alnum:]_"
				if ripgrep {
					word = `\pL\pM\p{Nd}\p{Pc}\x{200C}\x{200D}`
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
	}
	paths := options.paths
	recursive := ripgrep || flags['r'] || flags['R']
	if len(paths) == 0 && recursive && (!ripgrep || !c.HasStdin) {
		paths = []string{"."}
	}
	if len(paths) == 0 {
		paths = []string{"-"}
	}
	matched := false
	var outputErr error
	output := func(value string) error {
		outputErr = writeText(c.Stdout, value)
		return outputErr
	}
	search := func(name string, r io.Reader, prefix bool) error {
		lineNumber, count := 0, 0
		header := ""
		if !flags['h'] && (prefix || flags['H']) {
			header = name + ":"
		}
		err := textLines(ctx, r, func(line string) error {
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
		return textInputs(ctx, c, []string{name}, func(_ string, r io.Reader) error {
			return search(displayName, r, prefix)
		})
	}
	var searchFailure error
	var prepareSearch func(context.Context, string) error
	for _, target := range paths {
		var searchErr error
		switch {
		case target == "-":
			name := "(standard input)"
			if ripgrep {
				name = "<stdin>"
			}
			searchErr = search(name, stdin, len(paths) > 1)
		case !recursive:
			searchErr = readFile(target, target, len(paths) > 1)
		default:
			searchErr = walkPath(ctx, c.FS, target, func(name string, entry scm.Entry, depth int) error {
				if ripgrep && !options.hidden && depth > 0 && strings.HasPrefix(path.Base(name), ".") {
					if entry.Mode.IsDir() {
						return fs.SkipDir
					}
					return nil
				}
				if entry.Mode.IsDir() {
					if flags['q'] {
						return nil
					}
					if prepareSearch == nil {
						prepareSearch = c.FS.SearchPreparation()
					}
					return prepareSearch(ctx, name)
				}
				if depth > 0 && !entry.Mode.IsRegular() {
					return nil
				}
				displayName := name
				if len(options.paths) == 0 && ripgrep {
					displayName = strings.TrimPrefix(name, "./")
				}
				return readFile(name, displayName, len(paths) > 1 || depth > 0)
			})
		}
		if searchErr == stopTextSearch {
			return nil
		}
		if outputErr != nil {
			return outputErr
		}
		if searchErr != nil {
			searchFailure = failure(searchErr)
			if !errors.Is(searchFailure, Exit(2)) {
				return searchFailure
			}
		}
	}
	if searchFailure != nil {
		return searchFailure
	}
	if !matched {
		return Exit(1)
	}
	return nil
}
