package shell

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
)

type globArgument struct {
	value string
	fold  bool
}

type textSearch struct {
	palette                              *searchPalette
	color                                bool
	styleBytes                           int64
	json                                 bool
	stats                                bool
	mmap                                 *bool
	recordEnd                            string
	crlf, crlfTextEnd, trim              bool
	template                             *string
	replacement                          []replacementPart
	maxColumns                           int
	preview                              bool
	maxFileSize                          *uint64
	passthru                             bool
	ignoreDiagnostic                     func(string, bool) error
	previousDir                          string
	noIgnoreMessages                     bool
	ignoreFiles                          []string
	extraRules                           []ignoreRule
	globArgs                             []globArgument
	foldGlobs, foldIgnore                bool
	noFiles, noExclude                   bool
	encoding                             searchEncoding
	byteMode                             bool
	column, noColumn, heading, vimgrep   bool
	dotall                               bool
	grepFilters                          grepFilters
	files, typeList, binary              bool
	modified, reverse                    bool
	follow, singleThread                 bool
	noDot, noVCS, noParent, noRequireGit bool
	unrestricted, maxDepth               int
	globs                                fileRules
	types                                []typeRule
	typeDefs                             *typeDefinitions
	flags                                map[byte]bool
	sources                              []patternSource
	paths                                []string
	hidden                               bool
	help                                 bool
	countMatches                         bool
	includeZero                          bool
	before, after, maxCount              int
	showContext                          bool
	groupSeparator                       string
	matchSeparator, contextSeparator     string
	pathSeparator                        string
}

func parseTextSearch(args []string, ripgrep bool) (textSearch, error) {
	options := textSearch{recordEnd: "\n", flags: make(map[byte]bool), before: -1, after: -1, maxCount: -1, maxDepth: -1, groupSeparator: "--\n", matchSeparator: ":", contextSeparator: "-"}
	if !ripgrep {
		// GNU grep distinguishes the default limit from an explicit
		// negative -m when checking whether an input is also stdout.
		options.maxCount = math.MaxInt
	}
	contextLines := -1
	var operands []string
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
		if arg == "--" {
			operands = append(operands, args...)
			break
		}
		if strings.HasPrefix(arg, "--") {
			// The fourth occurrence fails before any attached value is checked.
			if ripgrep && options.unrestricted == 3 && long == "--unrestricted" {
				return options, tooManyUnrestricted(long)
			}
			if ripgrep && (arg == "--passthru" || arg == "--passthrough") {
				options.passthru = true
				options.before, options.after, contextLines = -1, -1, -1
				continue
			}
			if options.setLong(arg, ripgrep) {
				continue
			}
			if ripgrep {
				return options, fmt.Errorf("unrecognized flag %s", arg)
			}
			return options, fmt.Errorf("unrecognized option '%s'\n%s", arg, grepUsage)
		}
		for i := 1; i < len(arg); i++ {
			flag := arg[i]
			if strings.IndexByte("efABCm", flag) >= 0 || ripgrep && strings.IndexByte("gtTdjEMr", flag) >= 0 {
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
			allowed := "abniFvclqHhxwo"
			if ripgrep {
				allowed += "IsUSN0u.Lp"
			} else {
				allowed += "rREsILZGz"
			}
			if strings.IndexByte(allowed, flag) < 0 {
				if ripgrep {
					return options, fmt.Errorf("unrecognized flag -%c", flag)
				}
				return options, fmt.Errorf("invalid option -- '%c'\n%s", flag, grepUsage)
			}
			if flag == 'u' && options.unrestricted == 3 {
				return options, tooManyUnrestricted("-u")
			}
			options.setShort(flag, ripgrep)
		}
	}
	for _, arg := range options.globArgs {
		if err := options.globs.add(arg.value, arg.fold || options.foldGlobs); err != nil {
			return options, err
		}
	}
	if options.vimgrep {
		options.heading = false
		options.column = !options.noColumn
		options.flags['H'] = !options.flags['h']
	}
	if (options.column || options.vimgrep) && !options.flags['N'] {
		options.flags['n'] = true
	}
	if options.json {
		options.stats = true
		options.color = false
		options.template = nil
		options.heading = false
		options.groupSeparator = ""
		delete(options.flags, 'o')
	}
	if options.color {
		options.colors().compile()
	}
	// Per-side options override -C regardless of flag order.
	if options.before < 0 {
		options.before = contextLines
	}
	if options.after < 0 {
		options.after = contextLines
	}
	options.showContext = options.passthru || options.before > 0 || options.after > 0 || !ripgrep && (options.before == 0 || options.after == 0)
	if ripgrep && options.groupSeparator != "" {
		options.groupSeparator = strings.TrimSuffix(options.groupSeparator, "\n") + options.outputEnd()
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
	if len(options.sources) == 0 {
		if len(operands) == 0 {
			if ripgrep {
				return options, errors.New("ripgrep requires at least one pattern to execute a search")
			}
			return options, errors.New(grepUsage)
		}
		options.sources = []patternSource{{value: operands[0]}}
		operands = operands[1:]
	}
	options.paths = operands
	return options, nil
}

// Alias spellings share the short option's interactions and precedence.
var searchAliases = map[string]byte{
	"--line-number": 'n', "--byte-offset": 'b', "--ignore-case": 'i',
	"--fixed-strings": 'F', "--text": 'a', "--invert-match": 'v',
	"--only-matching": 'o', "--count": 'c', "--files-with-matches": 'l',
	"--quiet": 'q', "--with-filename": 'H', "--word-regexp": 'w', "--line-regexp": 'x',
}

var rgAliases = map[string]byte{
	"--pretty": 'p', "--smart-case": 'S', "--case-sensitive": 's', "--no-line-number": 'N',
	"--no-filename": 'I', "--multiline": 'U', "--follow": 'L', "--null": '0',
	"--unrestricted": 'u', "--help": 'h', "--hidden": '.',
}

var grepAliases = map[string]byte{
	"--no-messages": 's', "--silent": 'q', "--null": 'Z', "--basic-regexp": 'G',
	"--extended-regexp": 'E', "--recursive": 'r', "--dereference-recursive": 'R',
	"--no-filename": 'h',
}

// Ripgrep selects one output mode. The last mode flag also determines
// whether the first operand is a pattern or a path. Quiet is independent.
func (o *textSearch) resetMode() {
	o.json, o.files, o.typeList, o.countMatches = false, false, false, false
	delete(o.flags, 'c')
	delete(o.flags, 'l')
	delete(o.flags, 'L')
}

// --[no-]ignore sets each implicit ignore source in argument order.
// Explicit --ignore-file rules and --require-git are independent.
func (o *textSearch) setNoIgnore(disabled bool) {
	o.noDot, o.noVCS, o.noExclude, o.noParent = disabled, disabled, disabled, disabled
}

func (o *textSearch) setLong(arg string, rg bool) bool {
	flag := searchAliases[arg]
	if flag == 0 {
		if rg {
			flag = rgAliases[arg]
		} else {
			flag = grepAliases[arg]
		}
	}
	if flag != 0 {
		o.setShort(flag, rg)
		return true
	}
	if arg == "--null-data" {
		o.crlf = false
		o.recordEnd = "\x00"
		return true
	}
	if arg == "--files-without-match" {
		if rg {
			o.resetMode()
		} else {
			delete(o.flags, 'l')
		}
		o.flags['L'] = true
		return true
	}
	if !rg {
		switch arg {
		case "--no-ignore-case":
			delete(o.flags, 'i')
		case "--no-group-separator":
			o.groupSeparator = ""
		default:
			return false
		}
		return true
	}
	switch arg {
	case "--trim", "--no-trim":
		o.trim = arg == "--trim"
	case "--crlf":
		o.crlf, o.recordEnd = true, "\n"
	case "--no-crlf":
		o.crlf = false
	case "--json", "--no-json":
		if arg == "--json" {
			o.resetMode()
		}
		o.json = arg == "--json"
	case "--stats", "--no-stats":
		o.stats = arg == "--stats"
	case "--sort-files":
		o.singleThread, o.modified, o.reverse = true, false, false
	case "--no-config":
		// The embedded command never loads host configuration.
	case "--mmap", "--no-mmap":
		enabled := arg == "--mmap"
		o.mmap = &enabled
	case "--max-columns-preview", "--no-max-columns-preview":
		o.preview = arg == "--max-columns-preview"
	case "--no-context-separator":
		o.groupSeparator = ""
	case "--no-encoding":
		o.encoding = searchEncoding{}
	case "--unicode", "--no-unicode":
		o.byteMode = arg == "--no-unicode"
	case "--heading", "--no-heading":
		o.heading = arg == "--heading"
	case "--column", "--no-column":
		o.column = arg == "--column"
		o.noColumn = !o.column
	case "--vimgrep":
		o.vimgrep = true
	case "--no-byte-offset":
		delete(o.flags, 'b')
	case "--no-follow":
		o.follow = false
	case "--files":
		o.resetMode()
		o.files = true
	case "--type-list":
		o.resetMode()
		o.typeList = true
	case "--ignore-file-case-insensitive", "--no-ignore-file-case-insensitive":
		o.foldIgnore = arg == "--ignore-file-case-insensitive"
	case "--glob-case-insensitive", "--no-glob-case-insensitive":
		o.foldGlobs = arg == "--glob-case-insensitive"
	case "--ignore-files", "--no-ignore-files":
		o.noFiles = arg == "--no-ignore-files"
	case "--ignore-exclude", "--no-ignore-exclude":
		o.noExclude = arg == "--no-ignore-exclude"
	case "--ignore-global", "--no-ignore-global":
		// The reference's private HOME has no global Git configuration.
	case "--ignore-dot", "--no-ignore-dot":
		o.noDot = arg == "--no-ignore-dot"
	case "--ignore-vcs", "--no-ignore-vcs":
		o.noVCS = arg == "--no-ignore-vcs"
	case "--ignore-parent", "--no-ignore-parent":
		o.noParent = arg == "--no-ignore-parent"
	case "--require-git", "--no-require-git":
		o.noRequireGit = arg == "--no-require-git"
	case "--binary", "--no-binary":
		o.binary = arg == "--binary"
	case "--no-hidden":
		o.hidden = false
	case "--ignore", "--no-ignore":
		o.setNoIgnore(arg == "--no-ignore")
	case "--no-fixed-strings":
		delete(o.flags, 'F')
	case "--no-text":
		delete(o.flags, 'a')
	case "--no-invert-match":
		delete(o.flags, 'v')
	case "--no-only-matching":
		delete(o.flags, 'o')
	case "--ignore-messages", "--no-ignore-messages":
		o.noIgnoreMessages = arg == "--no-ignore-messages"
	case "--no-messages", "--messages":
		o.flags['s'] = arg == "--no-messages"
	case "--include-zero", "--no-include-zero":
		o.includeZero = arg == "--include-zero"
	case "--count-matches":
		o.setShort('c', true)
		o.countMatches = true
	case "--no-multiline":
		delete(o.flags, 'U')
	case "--multiline-dotall", "--no-multiline-dotall":
		o.dotall = arg == "--multiline-dotall"
	default:
		return false
	}
	return true
}

func (o *textSearch) setShort(flag byte, ripgrep bool) {
	if !ripgrep {
		switch flag {
		case 'z':
			o.recordEnd = "\x00"
			return
		case 'r', 'R':
			o.flags['r'] = true
			o.follow = flag == 'R'
			return
		case 'I':
			delete(o.flags, 'a')
		case 'a':
			delete(o.flags, 'I')
		case 'Z':
			flag = '0'
		case 'L':
			delete(o.flags, 'l')
		}
	}
	if ripgrep {
		switch flag {
		case 'p':
			o.color, o.heading = true, true
			o.setShort('n', true)
			return
		case 'L':
			o.follow = true
			return
		case '.':
			o.hidden = true
			return
		case 'u':
			// Each occurrence changes only its own setting. For example,
			// -u --ignore -u includes hidden files and keeps ignore rules.
			o.unrestricted++
			switch o.unrestricted {
			case 1:
				o.setNoIgnore(true)
			case 2:
				o.hidden = true
			case 3:
				o.binary = true
			}
			return
		case 'h':
			o.help = true
			return
		case 'I':
			flag = 'h'
		case 'i', 's', 'S':
			delete(o.flags, 'S')
			delete(o.flags, 'i')
			if flag != 's' {
				o.flags[flag] = true
			}
			return
		case 'N':
			delete(o.flags, 'n')
		case 'n':
			delete(o.flags, 'N')
		case 'w':
			delete(o.flags, 'x')
		case 'x':
			delete(o.flags, 'w')
		}
	}
	switch flag {
	case 'H':
		delete(o.flags, 'h')
	case 'h':
		delete(o.flags, 'H')
	case 'c', 'l':
		if ripgrep {
			o.resetMode()
		} else if flag == 'l' {
			delete(o.flags, 'L')
		}
	}
	o.flags[flag] = true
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

var searchValueFlags = map[string]byte{
	"--file": 'f', "--regexp": 'e', "--before-context": 'B', "--after-context": 'A', "--context": 'C', "--max-count": 'm',
}

var grepValueFlags = map[string]byte{
	"--group-separator": ':', "--include": 'i', "--exclude": 'x', "--exclude-dir": 'D', "--binary-files": 'b',
}

var ripgrepValueFlags = map[string]byte{
	"--replace": 'r', "--max-columns": 'M', "--max-filesize": 'Z', "--ignore-file": 'X', "--context-separator": ':', "--encoding": 'E', "--glob": 'g', "--iglob": 'G', "--type": 't', "--type-not": 'T', "--max-depth": 'd',
	"--type-add": 'a', "--type-clear": 'y',
	"--path-separator": '/', "--field-match-separator": '=', "--field-context-separator": '-',
	"--threads": 'j', "--sort": 'p', "--sortr": 'P', "--color": 'K', "--colors": 'k',
}

func tooManyUnrestricted(name string) error {
	return fmt.Errorf("error parsing flag %s: flag can only be repeated up to 3 times", name)
}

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
	case '/':
		sep := searchSeparator(value)
		if len(sep) > 1 {
			return fmt.Errorf("error parsing flag %s: A path separator must be exactly one byte, but the given separator is %d bytes: %s\nIn some shells on Windows '/' is automatically expanded. Use '//' instead.", name, len(sep), value)
		}
		options.pathSeparator = sep
		return nil
	case '=':
		options.matchSeparator = searchSeparator(value)
		return nil
	case '-':
		options.contextSeparator = searchSeparator(value)
		return nil
	case ':':
		if rg {
			value = searchSeparator(value)
		}
		options.groupSeparator = value + "\n"
		return nil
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
	case 'r':
		options.template = &value
		return nil
	case 'Z':
		size, err := parseSearchSize(value)
		if err != nil {
			return fmt.Errorf("error parsing flag %s: invalid size: %w", name, err)
		}
		options.maxFileSize = &size
		return nil
	case 'X':
		options.ignoreFiles = append(options.ignoreFiles, value)
		return nil
	case 'g', 'G':
		options.globArgs = append(options.globArgs, globArgument{value, flag == 'G'})
		return nil
	case 'a', 'y':
		return options.editType(value, name == "--type-clear")
	case 't', 'T':
		return options.addType(value, flag == 't')
	case 'p', 'P':
		if value != "path" && value != "none" && value != "modified" {
			return fmt.Errorf("error parsing flag %s: choice '%s' is unrecognized", name, value)
		}
		options.singleThread = value != "none"
		options.modified = value == "modified"
		options.reverse = flag == 'P' && value != "none"
		return nil
	case 'k':
		if err := options.setColors(value); err != nil {
			return fmt.Errorf("error parsing flag %s: %w", name, err)
		}
		return nil
	case 'K':
		switch value {
		case "auto", "never":
			options.color = false
		case "always", "ansi":
			options.color = true
		default:
			return fmt.Errorf("error parsing flag %s: choice '%s' is unrecognized", name, value)
		}
		return nil
	}
	if flag == 'e' || flag == 'f' {
		options.sources = append(options.sources, patternSource{value: value, file: flag == 'f'})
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
	if flag == 'A' || flag == 'B' || flag == 'C' {
		options.passthru = false
	}
	switch flag {
	case 'B':
		options.before = n
	case 'A':
		options.after = n
	case 'C':
		*contextLines = n
	case 'M':
		options.maxColumns = n
	case 'm':
		options.maxCount = n
	case 'j':
		options.singleThread = n == 1
	case 'd':
		options.maxDepth = n
	}
	return nil
}

func parseSearchSize(value string) (uint64, error) {
	digits, shift := value, 0
	if len(value) > 0 {
		if i := strings.IndexByte("KMG", value[len(value)-1]); i >= 0 {
			digits, shift = value[:len(value)-1], 10*(i+1)
		}
	}
	n, err := strconv.ParseUint(digits, 10, 64)
	if errors.Is(err, strconv.ErrRange) {
		return 0, fmt.Errorf("invalid integer found in size '%s': number too large to fit in target type", value)
	}
	if err != nil {
		return 0, fmt.Errorf("invalid format for size '%s', which should be a non-empty sequence of digits followed by an optional 'K', 'M' or 'G' suffix", value)
	}
	if n<<shift>>shift != n {
		return 0, fmt.Errorf("size too big in '%s'", value)
	}
	return n << shift, nil
}
