package shell

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

type textSearch struct {
	encoding                             searchEncoding
	column, heading, vimgrep             bool
	dotall                               bool
	grepFilters                          grepFilters
	files, typeList, reverse, binary     bool
	follow, singleThread                 bool
	noDot, noVCS, noParent, noRequireGit bool
	unrestricted, maxDepth               int
	globs                                fileRules
	types                                []typeRule
	flags                                map[byte]bool
	patterns                             []string
	paths                                []string
	hidden                               bool
	noIgnore                             bool
	help                                 bool
	countMatches                         bool
	includeZero                          bool
	before, after, maxCount              int
	showContext                          bool
	groupSeparator                       string
}

func parseTextSearch(args []string, ripgrep bool) (textSearch, error) {
	options := textSearch{flags: make(map[byte]bool), before: -1, after: -1, maxCount: -1, maxDepth: -1, groupSeparator: "--\n"}
	contextLines := -1
	var operands []string
	var noColumn bool
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			operands = append(operands, arg)
			continue
		}
		long, value, attached := strings.Cut(arg, "=")
		flag := searchValueFlags[long]
		if flag == 0 {
			if ripgrep {
				flag = ripgrepValueFlags[long]
			} else {
				flag = grepValueFlags[long]
			}
		}
		if flag != 0 {
			if !attached {
				if len(args) == 0 {
					return options, missingSearchValue(long, ripgrep)
				}
				value, args = args[0], args[1:]
			}
			if err := options.setValue(flag, long, value, ripgrep, &contextLines); err != nil {
				return options, err
			}
			continue
		}
		if ripgrep && long == "--context-separator" || !ripgrep && long == "--group-separator" {
			if !attached {
				if len(args) == 0 {
					return options, missingSearchValue(long, ripgrep)
				}
				value, args = args[0], args[1:]
			}
			options.groupSeparator = value + "\n"
			continue
		}
		if ripgrep && arg == "--no-context-separator" || !ripgrep && arg == "--no-group-separator" {
			options.groupSeparator = ""
			continue
		}
		if ripgrep {
			switch arg {
			case "--no-encoding":
				options.encoding = searchEncoding{}
				continue
			case "--heading", "--no-heading":
				options.heading = arg == "--heading"
				continue
			case "--column", "--no-column":
				options.column = arg == "--column"
				noColumn = !options.column
				continue
			case "--vimgrep":
				options.vimgrep = true
				continue
			case "--no-byte-offset":
				delete(options.flags, 'b')
				continue
			case "--follow":
				options.follow = true
				continue
			case "--no-follow":
				options.follow = false
				continue
			case "--files":
				options.files = true
				continue
			case "--type-list":
				options.typeList = true
				continue
			case "--null":
				arg = "-0"
			case "--unrestricted":
				arg = "-u"
			case "--no-ignore-dot":
				options.noDot = true
				continue
			case "--no-ignore-vcs":
				options.noVCS = true
				continue
			case "--no-ignore-parent":
				options.noParent = true
				continue
			case "--no-require-git":
				options.noRequireGit = true
				continue
			case "--binary":
				options.binary = true
				continue
			case "--no-binary":
				options.binary = false
				continue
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
				delete(options.flags, 'L')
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
		case "--silent":
			if !ripgrep {
				arg = "-q"
			}
		case "--null":
			arg = "-Z"
		case "--basic-regexp":
			if !ripgrep {
				arg = "-G"
			}
		case "--extended-regexp":
			if !ripgrep {
				arg = "-E"
			}
		case "--no-ignore-case":
			if !ripgrep {
				delete(options.flags, 'i')
				continue
			}
		case "--files-without-match":
			delete(options.flags, 'l')
			if ripgrep {
				delete(options.flags, 'c')
			}
			options.flags['L'] = true
			continue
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
		case "--multiline":
			if ripgrep {
				arg = "-U"
			}
		case "--no-multiline":
			if ripgrep {
				delete(options.flags, 'U')
				continue
			}
		case "--multiline-dotall", "--no-multiline-dotall":
			if ripgrep {
				options.dotall = arg == "--multiline-dotall"
				continue
			}
		case "--recursive":
			if !ripgrep {
				arg = "-r"
			}
		case "--dereference-recursive":
			if !ripgrep {
				arg = "-R"
			}
		case "--line-number":
			arg = "-n"
		case "--byte-offset":
			arg = "-b"
		case "--ignore-case":
			arg = "-i"
		case "--case-sensitive":
			if ripgrep {
				arg = "-s"
			}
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
		for i := 1; i < len(arg); i++ {
			flag := arg[i]
			if strings.IndexByte("eABCm", flag) >= 0 || ripgrep && strings.IndexByte("gtTdjE", flag) >= 0 {
				name := "-" + string(flag)
				value := arg[i+1:]
				if value == "" {
					if len(args) == 0 {
						return options, missingSearchValue(name, ripgrep)
					}
					value, args = args[0], args[1:]
				}
				if err := options.setValue(flag, name, value, ripgrep, &contextLines); err != nil {
					return options, err
				}
				break
			}
			allowed := "abniFvclqHhxw"
			if ripgrep {
				allowed += "IsUSoN0u.L"
			} else {
				allowed += "rREosILZG"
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
			if !ripgrep {
				switch flag {
				case 'r', 'R':
					options.flags['r'] = true
					options.follow = flag == 'R'
					continue
				case 'I':
					delete(options.flags, 'a')
				case 'a':
					delete(options.flags, 'I')
				case 'Z':
					flag = '0'
				case 'L':
					delete(options.flags, 'l')
				}
			}
			if ripgrep {
				switch flag {
				case 'L':
					options.follow = true
					continue
				case '.':
					options.hidden = true
					continue
				case 'u':
					options.unrestricted++
					options.noIgnore = true
					if options.unrestricted >= 2 {
						options.hidden = true
					}
					if options.unrestricted >= 3 {
						options.binary = true
					}
					continue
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
					delete(options.flags, 'L')
					options.countMatches = false
				}
			case 'l':
				delete(options.flags, 'L')
				if ripgrep {
					delete(options.flags, 'c')
				}
			}
			options.flags[flag] = true
		}
	}
parsed:
	if options.vimgrep {
		options.column = !noColumn
		options.flags['H'] = !options.flags['h']
	}
	if (options.column || options.vimgrep) && !options.flags['N'] {
		options.flags['n'] = true
	}
	// Per-side options override -C regardless of flag order.
	if options.before < 0 {
		options.before = contextLines
	}
	if options.after < 0 {
		options.after = contextLines
	}
	options.showContext = options.before > 0 || options.after > 0 || !ripgrep && (options.before == 0 || options.after == 0)
	if !ripgrep && options.flags['o'] {
		options.showContext = false
	}
	options.before = max(0, options.before)
	options.after = max(0, options.after)
	if !ripgrep && (options.flags['F'] && options.flags['E'] || options.flags['G'] && (options.flags['E'] || options.flags['F'])) {
		return options, errors.New("conflicting matchers specified")
	}
	if options.files || options.typeList {
		options.paths = operands
		return options, nil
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

var searchValueFlags = map[string]byte{"--regexp": 'e', "--before-context": 'B', "--after-context": 'A', "--context": 'C', "--max-count": 'm'}

var grepValueFlags = map[string]byte{
	"--include": 'i', "--exclude": 'x', "--exclude-dir": 'D', "--binary-files": 'b',
}

var ripgrepValueFlags = map[string]byte{"--encoding": 'E', "--glob": 'g', "--iglob": 'G', "--type": 't', "--type-not": 'T', "--max-depth": 'd', "--threads": 'j', "--sort": 'p', "--sortr": 'P', "--color": 'K'}

func missingSearchValue(name string, rg bool) error {
	if rg {
		return fmt.Errorf("missing value for flag %s: missing argument for option '%s'", name, name)
	}
	if strings.HasPrefix(name, "--") {
		return fmt.Errorf("option '%s' requires an argument\n%s", name, grepUsage)
	}
	return fmt.Errorf("option requires an argument -- '%s'\n%s", name[1:], grepUsage)
}

func (options *textSearch) setValue(flag byte, name, value string, rg bool, contextLines *int) error {
	switch flag {
	case 'i', 'x':
		options.grepFilters.files = append(options.grepFilters.files, grepRule{value, flag == 'i'})
		return nil
	case 'D':
		options.grepFilters.dirs = append(options.grepFilters.dirs, strings.TrimRight(value, "/"))
		return nil
	case 'b':
		if value != "without-match" && value != "text" && value != "binary" {
			return errors.New("unknown binary-files type")
		}
		options.flags['I'] = value == "without-match"
		options.flags['a'] = value == "text"
		return nil
	case 'E':
		return options.encoding.set(name, value)
	case 'g', 'G':
		glob, negate := strings.CutPrefix(value, "!")
		return options.globs.add(glob, !negate, flag == 'G')
	case 't', 'T':
		return options.addType(value, flag == 't')
	case 'p', 'P':
		if value != "path" && value != "none" {
			return fmt.Errorf("unsupported sort key: %s", value)
		}
		options.singleThread = value != "none"
		options.reverse = flag == 'P' && value == "path"
		return nil
	case 'K':
		if value != "auto" && value != "never" {
			return fmt.Errorf("unsupported color mode: %s", value)
		}
		return nil
	}
	if flag == 'e' {
		options.patterns = append(options.patterns, value)
		return nil
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 && (rg || flag != 'm') {
		if rg {
			return fmt.Errorf("error parsing flag %s: value is not a valid number: invalid digit found in string", name)
		}
		if flag == 'm' {
			return fmt.Errorf("invalid max count")
		}
		return fmt.Errorf("%s: invalid context length argument", value)
	}
	switch flag {
	case 'B':
		options.before = n
	case 'A':
		options.after = n
	case 'C':
		*contextLines = n
	case 'm':
		options.maxCount = n
	case 'j':
		options.singleThread = n == 1
	case 'd':
		options.maxDepth = n
	}
	return nil
}
