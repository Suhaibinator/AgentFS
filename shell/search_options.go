package shell

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
)

type textSearch struct {
	flags        map[byte]bool
	patterns     []string
	paths        []string
	hidden       bool
	noIgnore     bool
	help         bool
	countMatches bool
	includeZero  bool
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
		if ripgrep {
			switch arg {
			case "--smart-case":
				arg = "-S"
			case "--no-line-number":
				arg = "-N"
			case "--no-hidden":
				options.hidden = false
				continue
			case "--ignore":
				options.noIgnore = false
				continue
			case "--no-fixed-strings":
				delete(options.flags, 'F')
				continue
			case "--no-text":
				delete(options.flags, 'a')
				continue
			case "--no-invert-match":
				delete(options.flags, 'v')
				continue
			case "--no-only-matching":
				delete(options.flags, 'o')
				continue
			case "--no-messages":
				options.flags['s'] = true
				continue
			case "--messages":
				delete(options.flags, 's')
				continue
			case "--include-zero":
				options.includeZero = true
				continue
			case "--no-include-zero":
				options.includeZero = false
				continue
			case "--count-matches":
				options.flags['c'] = true
				delete(options.flags, 'l')
				options.countMatches = true
				continue
			}
		}
		switch arg {
		case "--":
			operands = append(operands, args...)
			goto parsed
		case "--no-messages":
			arg = "-s"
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
				allowed += "IsUSoN"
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
				case 'i', 's', 'S':
					delete(options.flags, 'S')
					delete(options.flags, 'i')
					if flag != 's' {
						options.flags[flag] = true
					}
					continue
				case 'N':
					delete(options.flags, 'n')
				case 'n':
					delete(options.flags, 'N')
				case 'w':
					delete(options.flags, 'x')
				case 'x':
					delete(options.flags, 'w')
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
					options.countMatches = false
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
	if options.flags['S'] {
		options.flags['i'] = smartIgnoreCase(options.patterns, options.flags['F'])
	}
	options.paths = operands
	return options, nil
}

// Smart case ignores regex syntax such as the S in \S. An uppercase
// literal in any of the patterns makes the entire search case-sensitive.
func smartIgnoreCase(patterns []string, fixed bool) bool {
	literal := false
	for _, pattern := range patterns {
		escape := false
		for _, r := range pattern {
			if !fixed {
				if escape {
					escape = false
					continue
				}
				if r == '\\' {
					escape = true
					continue
				}
				if strings.ContainsRune("^$.+*?()[]{}|", r) {
					continue
				}
			}
			literal = true
			if unicode.IsUpper(r) {
				return false
			}
		}
	}
	return literal
}
