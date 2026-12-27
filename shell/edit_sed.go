package shell

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"regexp"
	"regexp/syntax"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

type sedPattern struct {
	*lineRegexp
	literal   []byte
	anchor    syntax.EmptyOp // optional bare anchor alternative to literal
	startOnly bool
	suffix    *regexp.Regexp
}

type sedAddress struct {
	line       int
	last       bool
	pattern    *sedPattern
	expression bool
}

func (address sedAddress) matches(line []byte, number int, last func() (bool, error), previous **sedPattern) (bool, error) {
	switch {
	case address.line > 0:
		return address.line == number, nil
	case address.last:
		return last()
	case address.expression:
		pattern, err := resolveSedRegexp(address.pattern, previous)
		if err != nil {
			return false, err
		}
		return pattern.Match(line), nil
	default:
		return true, nil
	}
}

type sedOperation struct {
	address     sedAddress
	end         *sedAddress
	command     byte
	pattern     *sedPattern
	replacement string
	maxGroup    int
	occurrence  int
	global      bool
	print       bool
}

func sed(ctx context.Context, c *Call) error {
	var expressions, paths []string
	inPlace, quiet, extended := false, false, false
parse:
	for i := 0; i < len(c.Args); i++ {
		arg := c.Args[i]
		switch {
		case arg == "--":
			paths = append(paths, c.Args[i+1:]...)
			break parse
		case strings.HasPrefix(arg, "-") && len(arg) > 1:
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'i':
					if j+1 < len(arg) {
						return usageErrorf("unsupported option %q: -i does not accept an attached backup suffix", arg)
					}
					inPlace = true
				case 'n':
					quiet = true
				case 'E', 'r':
					extended = true
				case 'e':
					if j+1 < len(arg) {
						expressions = append(expressions, arg[j+1:])
					} else {
						i++
						if i == len(c.Args) {
							return usageErrorf("-e requires an expression")
						}
						expressions = append(expressions, c.Args[i])
					}
					j = len(arg)
				default:
					return usageErrorf("unsupported option %q", arg)
				}
			}
		default:
			paths = append(paths, arg)
		}
	}
	if len(expressions) == 0 {
		if len(paths) == 0 {
			return usageErrorf("missing sed expression")
		}
		expressions, paths = paths[:1], paths[1:]
	}
	var env map[string]string
	if c.FS != nil {
		env = c.FS.State.Env
	}
	utf8Locale := usesUTF8Locale(env)
	dialect := posixDialect{
		extended: extended, sed: true, byteMode: !utf8Locale, unicodeClasses: utf8Locale,
		backreferenceHint: "Spell out the repeated text instead",
	}
	var operations []sedOperation
	for _, expression := range expressions {
		parsed, err := parseSed(expression, dialect)
		if err != nil {
			return usageErrorf("%v", err)
		}
		operations = append(operations, parsed...)
	}
	if inPlace {
		if len(paths) == 0 {
			return sedInputError(c, errors.New("no input files"), 4)
		}
		// For an in-place edit, even "-" is a literal file name.
		return atomicEdit(c, func() error {
			for _, name := range paths {
				entry, err := c.statEditPath(ctx, name)
				if err != nil {
					return sedReadError(c, name, err)
				}
				if !entry.Mode.IsRegular() {
					return sedInputError(c, fmt.Errorf("couldn't edit %s: not a regular file", name), 4)
				}
				data, err := readTextFile(ctx, c.FS, name)
				if err != nil {
					return sedReadError(c, name, err)
				}
				var output bytes.Buffer
				file := &Call{Stdin: bytes.NewReader(data), Stdout: &output}
				if err := runSed(ctx, file, nil, operations, quiet); err != nil {
					return err
				}
				if err := c.FS.WriteFile(ctx, name, output.Bytes()); err != nil {
					return err
				}
			}
			return nil
		})
	}
	return runSed(ctx, c, paths, operations, quiet)
}

func parseSed(script string, dialect posixDialect) ([]sedOperation, error) {
	var operations []sedOperation
	for {
		script = strings.TrimLeft(script, " \t\n;")
		if script == "" {
			return operations, nil
		}
		var operation sedOperation
		address, rest, err := parseSedAddress(script, dialect)
		if err != nil {
			return nil, err
		}
		operation.address = address
		script = strings.TrimLeft(rest, " \t")
		if script != "" && script[0] == ',' {
			if address == (sedAddress{}) {
				return nil, errors.New("missing start of sed range")
			}
			end, rest, err := parseSedAddress(strings.TrimLeft(script[1:], " \t"), dialect)
			if err != nil {
				return nil, err
			}
			if end == (sedAddress{}) {
				return nil, errors.New("missing end of sed range")
			}
			operation.end, script = &end, rest
		}
		script = strings.TrimLeft(script, " \t")
		if script == "" {
			return nil, errors.New("missing sed command")
		}
		operation.command, script = script[0], script[1:]
		switch operation.command {
		case 'p', 'd':
		case 's':
			if script == "" || script[0] == '\\' || script[0] == '\n' {
				return nil, errors.New("invalid sed substitution delimiter")
			}
			delimiter := script[0]
			pattern, rest, err := sedField(script[1:], delimiter, false)
			if err != nil {
				return nil, err
			}
			operation.pattern, err = sedRegexp(pattern, dialect)
			if err != nil {
				return nil, err
			}
			operation.replacement, script, err = sedField(rest, delimiter, true)
			if err != nil {
				return nil, err
			}
			for i := 0; i+1 < len(operation.replacement); i++ {
				if operation.replacement[i] == '\\' {
					i++
					if char := operation.replacement[i]; char >= '1' && char <= '9' {
						operation.maxGroup = max(operation.maxGroup, int(char-'0'))
					}
				}
			}
			if operation.pattern != nil && operation.maxGroup > operation.pattern.NumSubexp() {
				return nil, fmt.Errorf("sed: replacement refers to undefined group %d", operation.maxGroup)
			}
			script, err = operation.parseSubstitutionFlags(script)
			if err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("unsupported sed command %q", operation.command)
		}
		script = strings.TrimLeft(script, " \t")
		if script != "" && script[0] != ';' && script[0] != '\n' {
			return nil, fmt.Errorf("unexpected sed expression suffix %q", script)
		}
		operations = append(operations, operation)
	}
}

func (operation *sedOperation) parseSubstitutionFlags(script string) (string, error) {
	for script != "" {
		switch script[0] {
		case ' ', '\t':
		case 'g':
			if operation.global {
				return "", errors.New("repeated sed substitution flag 'g'")
			}
			operation.global = true
		case 'p':
			operation.print = true
		default:
			digits, rest := decimalDigits(script)
			if digits == "" {
				return script, nil
			}
			if operation.occurrence != 0 {
				return "", errors.New("repeated sed substitution number")
			}
			number, err := strconv.Atoi(digits)
			if err != nil || number == 0 {
				return "", fmt.Errorf("invalid sed substitution number %q", digits)
			}
			operation.occurrence, script = number, rest
			continue
		}
		script = script[1:]
	}
	return script, nil
}

func parseSedAddress(script string, dialect posixDialect) (sedAddress, string, error) {
	var address sedAddress
	if script == "" {
		return address, script, nil
	}
	switch {
	case script[0] >= '0' && script[0] <= '9':
		end := 1
		for end < len(script) && script[end] >= '0' && script[end] <= '9' {
			end++
		}
		line, err := strconv.Atoi(script[:end])
		if err != nil || line == 0 {
			return address, "", fmt.Errorf("invalid sed line address %q", script[:end])
		}
		address.line, script = line, script[end:]
	case script[0] == '$':
		address.last, script = true, script[1:]
	case script[0] == '/':
		pattern, rest, err := sedField(script[1:], '/', false)
		if err != nil {
			return address, "", err
		}
		address.pattern, err = sedRegexp(pattern, dialect)
		if err != nil {
			return address, "", err
		}
		address.expression = true
		script = rest
	}
	return address, script, nil
}

// sedField reads a regex or replacement up to an unescaped delimiter. As
// POSIX specifies, a delimiter inside a bracket expression is literal.
func sedField(value string, delimiter byte, replacement bool) (string, string, error) {
	var field strings.Builder
	for i := 0; i < len(value); i++ {
		if !replacement && value[i] == '[' {
			if end, ok := posixBracketEnd(value, i); ok {
				field.WriteString(value[i:end])
				i = end - 1
				continue
			}
		}
		switch value[i] {
		case delimiter:
			return field.String(), value[i+1:], nil
		case '\\':
			if i+1 < len(value) {
				i++
				if replacement || value[i] != delimiter {
					field.WriteByte('\\')
				}
			}
		}
		field.WriteByte(value[i])
	}
	return "", "", errors.New("unterminated sed expression")
}

func sedRegexp(value string, dialect posixDialect) (*sedPattern, error) {
	if value == "" {
		return nil, nil
	}
	value, numeric := decodeSedPatternBytes(value)
	if numeric && !utf8.ValidString(value) {
		// An explicitly escaped byte can match inside a multibyte
		// character, even when the rest of sed runs in a UTF-8 locale.
		dialect.byteMode, dialect.unicodeClasses = true, false
	}
	t := posixTranslator{pattern: value, dialect: dialect}
	translated, err := t.translate()
	if err != nil {
		return nil, err
	}
	// An earlier substitution can insert newlines into the pattern
	// space. GNU sed's dot matches them along with other characters.
	pattern, err := compilePOSIXLineRegexpMode("(?s)"+translated, dialect.unicodeClasses, true)
	if err != nil {
		return nil, err
	}
	if len(t.localeBrackets) == 0 && sedLiteralByteMatches(pattern) {
		pattern.byteMode, pattern.rejectInvalid = true, false
	}
	pattern.Longest()
	result := &sedPattern{lineRegexp: pattern, suffix: pattern.re}
	result.literal, result.anchor = sedLiteral(pattern)
	// A suffix has the same end as the pattern space, but a different
	// beginning. For alternatives that inspect their left context, match
	// one preceding character too. Its noncapturing dot leaves all user
	// groups unchanged and keeps ^ from matching a newly sliced suffix.
	result.startOnly = pattern.prog.StartCond()&syntax.EmptyBeginText != 0
	if result.startOnly || pattern.hasAssertions || result.literal != nil {
		return result, nil
	}
	for _, inst := range pattern.prog.Inst {
		if inst.Op == syntax.InstEmptyWidth && syntax.EmptyOp(inst.Arg)&^(syntax.EmptyEndText|syntax.EmptyEndLine) != 0 {
			// If the extra group exceeds a regexp limit, fall back to the VM.
			result.suffix, err = regexp.Compile("(?s:.)(?:" + pattern.re.String() + ")")
			if err == nil {
				result.suffix.Longest()
			}
			break
		}
	}
	return result, nil
}

// sedLiteral recognizes an ASCII literal, optionally paired with a bare
// ^ or $ in byte mode. Prog.Prefix stops at anchors, unlike LiteralPrefix
// which can report a complete prefix for ^x$.
func sedLiteral(pattern *lineRegexp) ([]byte, syntax.EmptyOp) {
	if pattern.prog == nil || pattern.re.NumSubexp() != 0 {
		return nil, 0
	}
	prog := *pattern.prog // change only the local start instruction
	var anchor syntax.EmptyOp
	if alt := prog.Inst[prog.Start]; alt.Op == syntax.InstAlt {
		if !pattern.byteMode {
			return nil, 0
		}
		boundary, other := alt.Out, alt.Arg
		if prog.Inst[boundary].Op != syntax.InstEmptyWidth {
			boundary, other = other, boundary
		}
		inst := prog.Inst[boundary]
		if inst.Op != syntax.InstEmptyWidth || prog.Inst[inst.Out].Op != syntax.InstMatch {
			return nil, 0
		}
		anchor = syntax.EmptyOp(inst.Arg)
		if anchor != syntax.EmptyBeginText && anchor != syntax.EmptyEndText {
			return nil, 0
		}
		prog.Start = int(other)
	}
	literal, complete := prog.Prefix()
	if !complete || literal == "" || utf8.RuneCountInString(literal) != len(literal) {
		return nil, 0
	}
	return []byte(literal), anchor
}

// GNU sed can advance one byte after an empty match, even inside a UTF-8
// character. Literal lists such as [ab] allow this, but even a singleton
// range like [a-a] needs rune positions, as do named classes and dots.
func sedLiteralByteMatches(pattern *lineRegexp) bool {
	if pattern.byteMode || pattern.hasAssertions || !pattern.re.MatchString("") {
		return false
	}
	for _, inst := range pattern.prog.Inst {
		switch inst.Op {
		case syntax.InstRuneAny, syntax.InstRuneAnyNotNL:
			return false
		case syntax.InstRune, syntax.InstRune1:
			if len(inst.Rune) > 0 && inst.Rune[len(inst.Rune)-1] >= utf8.RuneSelf {
				return false
			}
		}
	}
	return true
}

// GNU sed interprets numeric escapes before reading regex operators. Adjacent
// escapes can form a UTF-8 character, and an escaped decimal or hex value can
// also be half of a byte range inside brackets.
func decodeSedPatternBytes(value string) (string, bool) {
	var decoded strings.Builder
	rest := value
	numeric := false
	for {
		before, after, found := strings.Cut(rest, "\\")
		if !found || after == "" {
			decoded.WriteString(rest)
			return decoded.String(), numeric
		}
		decoded.WriteString(before)
		if strings.IndexByte("dox", after[0]) >= 0 {
			if v, end, ok := sedCharacterEscape(after, 0); ok {
				decoded.WriteByte(byte(v))
				rest = after[end:]
				numeric = true
				continue
			}
		}
		decoded.WriteByte('\\')
		decoded.WriteByte(after[0])
		rest = after[1:]
	}
}

func resolveSedRegexp(pattern *sedPattern, previous **sedPattern) (*sedPattern, error) {
	if pattern != nil {
		*previous = pattern
	}
	if *previous == nil {
		return nil, errors.New("sed: no previous regular expression")
	}
	return *previous, nil
}

func runSed(ctx context.Context, c *Call, paths []string, operations []sedOperation, quiet bool) error {
	ranges := make([]bool, len(operations))
	lineNumber := 0
	missingNewline := false
	firstOutput := true
	var previous *sedPattern
	process := func(raw string, last func() (bool, error)) error {
		lineNumber++
		line := []byte(strings.TrimSuffix(raw, "\n"))
		ending := ""
		if strings.HasSuffix(raw, "\n") {
			ending = "\n"
		}
		// GNU sed ends each output of an unterminated last line with a
		// newline when more output follows it.
		writeLine := func() error {
			prependNewline := missingNewline
			missingNewline = ending == ""
			if out, ok := c.Stdout.(*bufferedUtilityOutput); ok {
				// sed uses fwrite for the body and a separate putc for
				// the terminator. Only the body can publish a full block
				// when the first line exactly fills the buffer.
				if prependNewline {
					if err := out.WriteByte('\n'); err != nil {
						return err
					}
				}
				if err := writeGNUBlock(out, line, firstOutput); err != nil {
					return err
				}
				firstOutput = false
				if !missingNewline {
					return out.WriteByte('\n')
				}
				return nil
			}
			text := string(line) + ending
			if prependNewline {
				text = "\n" + text
			}
			return writeText(c.Stdout, text)
		}
		for j, operation := range operations {
			inRange := ranges[j]
			if !inRange {
				matched, err := operation.address.matches(line, lineNumber, last, &previous)
				if err != nil {
					return err
				}
				if !matched {
					continue
				}
			}
			if operation.end != nil {
				end := *operation.end
				switch {
				case end.line > 0:
					ranges[j] = lineNumber < end.line
				case end.last:
					done, err := last()
					if err != nil {
						return err
					}
					ranges[j] = !done
				default:
					ranges[j] = true
					if inRange {
						matched, err := end.matches(line, lineNumber, last, &previous)
						if err != nil {
							return err
						}
						ranges[j] = !matched
					}
				}
			}
			switch operation.command {
			case 'd':
				return nil
			case 'p':
				if err := writeLine(); err != nil {
					return err
				}
			case 's':
				pattern, err := resolveSedRegexp(operation.pattern, &previous)
				if err != nil {
					return err
				}
				if operation.maxGroup > pattern.NumSubexp() {
					return fmt.Errorf("sed: replacement refers to undefined group %d", operation.maxGroup)
				}
				operation.pattern = pattern
				var changed bool
				line, changed = operation.substitute(ctx, line)
				if err := ctx.Err(); err != nil {
					return err
				}
				if changed && operation.print {
					if err := writeLine(); err != nil {
						return err
					}
				}
			}
		}
		if !quiet {
			return writeLine()
		}
		return nil
	}

	return sedInputs(ctx, c, paths, process)
}

func sedInputs(ctx context.Context, c *Call, paths []string, process func(string, func() (bool, error)) error) error {
	if len(paths) == 0 {
		paths = []string{"-"}
	}
	stdin := c.Stdin
	if stdin == nil {
		stdin = strings.NewReader("")
	}
	var input *bufio.Reader
	var name string
	var status error
	output := outputRedirect(c.Stdout)
	var alias *fileInput
	closeAlias := func() {
		if alias != nil {
			c.shell.files.closeInput(alias)
			alias = nil
		}
	}
	defer closeAlias()
	// Advance to the next available byte, crossing empty operands. GNU
	// sed treats a directory as empty when evaluating $, but a normal
	// attempt to read the same operand fails.
	advance := func(lookahead bool) error {
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			if input != nil {
				_, err := input.Peek(1)
				if err == nil {
					return nil
				}
				input = nil
				if errors.Is(err, syscall.EISDIR) {
					if !lookahead {
						return sedInputError(c, fmt.Errorf("read error on %s: Is a directory", name), 4)
					}
				} else if err != io.EOF {
					return err
				}
			}
			closeAlias()
			if len(paths) == 0 {
				return nil
			}
			name, paths = paths[0], paths[1:]
			if name == "-" {
				name, input = "stdin", bufio.NewReader(stdin)
				continue
			}
			path, data, err := readResolvedTextFile(ctx, c.FS, name)
			switch {
			case err == nil && output != nil && output.file.path == path:
				// A named input has its own position but sees full blocks
				// as they are appended, just like redirected stdin.
				alias = output.file.openInput(data)
				input = bufio.NewReader(alias)
			case err == nil:
				input = bufio.NewReader(bytes.NewReader(data))
			case errors.Is(err, syscall.EISDIR):
				input = bufio.NewReader(directoryInput{})
			default:
				if err := sedReadError(c, name, err); err != Exit(2) {
					return err
				}
				status = Exit(2)
			}
		}
	}
	last := func() (bool, error) {
		err := advance(true)
		return input == nil, err
	}
	for {
		if err := advance(false); err != nil {
			return err
		}
		if input == nil {
			return status
		}
		line, err := input.ReadString('\n')
		if err == io.EOF {
			input = nil
		} else if err != nil {
			return err
		}
		if err := process(line, last); err != nil {
			return err
		}
	}
}

func sedReadError(c *Call, name string, err error) error {
	if isContextInterruption(err) || isLimitError(err) {
		return err
	}
	reason, _ := linuxError(err)
	return sedInputError(c, fmt.Errorf("can't read %s: %s", name, reason), 2)
}

func sedInputError(c *Call, err error, status int) error {
	if c.Stderr != nil {
		if writeErr := writeText(c.Stderr, fmt.Sprintf("sed: %v\n", err)); writeErr != nil {
			return writeErr
		}
	}
	return Exit(status)
}

func (p *sedPattern) regexpMatches(ctx context.Context, line []byte, captures bool, yield func([]int) bool) {
	if p.hasAssertions || p.suffix == nil || p.rejectInvalid && !utf8.Valid(line) {
		p.submatchIndices(ctx, string(line), captures)(yield)
		return
	}
	if p.byteMode {
		for _, b := range line {
			if b >= utf8.RuneSelf {
				input, offsets := regexpByteInput(string(line), true)
				find := (*regexp.Regexp).FindStringIndex
				if captures {
					find = (*regexp.Regexp).FindStringSubmatchIndex
				}
				scanSedMatches(ctx, p, input, find, offsets, nil, yield)
				return
			}
		}
	}
	p.scanBytes(ctx, line, captures, nil, yield)
}

func (p *sedPattern) scanBytes(ctx context.Context, line []byte, captures bool, previous []int, yield func([]int) bool) {
	find := (*regexp.Regexp).FindIndex
	if captures {
		find = (*regexp.Regexp).FindSubmatchIndex
	}
	scanSedMatches(ctx, p, line, find, nil, previous, yield)
}

// Search the original bytes or the encoded C-locale string without copying
// either. Both are valid UTF-8 here, so continuation bytes never start a match.
func scanSedMatches[T string | []byte](ctx context.Context, p *sedPattern, line T,
	find func(*regexp.Regexp, T) []int, offsets byteOffsets, previous []int, yield func([]int) bool,
) {
	next := func(pos int) int {
		pos++
		for pos < len(line) && !utf8.RuneStart(line[pos]) {
			pos++
		}
		return pos
	}
	pos, previousEnd := 0, -1
	if previous != nil {
		pos, previousEnd = previous[1], previous[1]
		if previous[0] == previous[1] {
			pos = next(pos)
		}
	}
	for pos <= len(line) && ctx.Err() == nil {
		re, offset := p.re, pos
		if pos > 0 && p.suffix != p.re {
			offset--
			for !utf8.RuneStart(line[offset]) {
				offset--
			}
			re = p.suffix
		}
		match := find(re, line[offset:])
		if match == nil {
			return
		}
		for i, index := range match {
			if index >= 0 {
				match[i] += offset
			}
		}
		if offset != pos {
			match[0] = next(match[0]) // skip the extra left-context rune
		}
		start, end := match[0], match[1]
		if start != end || end != previousEnd {
			if offsets != nil {
				for i, index := range match {
					if index >= 0 {
						match[i] = offsets.original(index)
					}
				}
			}
			if !yield(match) || p.startOnly {
				return
			}
		}
		pos, previousEnd = end, end
		if start == end {
			pos = next(pos)
		}
	}
}

// Literal matches can reuse one pair of offsets, even for a line with
// millions of occurrences. The caller consumes each match before advancing.
func (p *sedPattern) matches(ctx context.Context, line []byte, captures bool) iter.Seq[[]int] {
	return func(yield func([]int) bool) {
		if p.literal == nil {
			p.regexpMatches(ctx, line, captures, yield)
			return
		}
		var match [2]int
		pos := 0
		// At offset zero the nonempty literal wins over ^ in either order.
		if p.anchor == syntax.EmptyBeginText && !bytes.HasPrefix(line, p.literal) {
			if ctx.Err() != nil || !yield(match[:]) {
				return
			}
			pos++
		}
		for count := 0; pos < len(line); count++ {
			if (p.anchor != 0 || count%1024 == 0) && ctx.Err() != nil {
				return
			}
			index := bytes.Index(line[pos:], p.literal)
			if index < 0 {
				break
			}
			match[0] = pos + index
			pos = match[0] + len(p.literal)
			match[1] = pos
			if !yield(match[:]) {
				return
			}
		}
		// A trailing literal suppresses the adjacent empty end match.
		if p.anchor == syntax.EmptyEndText && (len(line) == 0 || pos < len(line)) && ctx.Err() == nil {
			match[0], match[1] = len(line), len(line)
			yield(match[:])
		}
	}
}

func (operation sedOperation) substitutionMatches(ctx context.Context, line []byte) iter.Seq[[]int] {
	return func(yield func([]int) bool) {
		p := operation.pattern
		if !operation.global || p.suffix == nil || p.suffix == p.re || p.byteMode || !utf8.Valid(line) {
			p.matches(ctx, line, operation.maxGroup > 0)(yield)
			return
		}
		// Mixed anchors such as ^x|x$ often match just the two ends.
		// Bound the initial search and resume after its final match so
		// even a third match near the end never causes a second scan.
		if ctx.Err() != nil {
			return
		}
		const limit = 3
		matches := p.re.FindAllSubmatchIndex(line, limit)
		for _, match := range matches {
			if ctx.Err() != nil || !yield(match) {
				return
			}
		}
		if len(matches) == limit {
			p.scanBytes(ctx, line, operation.maxGroup > 0, matches[limit-1], yield)
		}
	}
}

func (operation sedOperation) substitute(ctx context.Context, line []byte) ([]byte, bool) {
	// The number selects the first replacement. With g, GNU sed also
	// replaces every subsequent match in the current pattern space.
	first := max(1, operation.occurrence)
	if first > len(line)+1 {
		return line, false
	}
	var output bytes.Buffer
	end, count := 0, 0
	var literal []byte
	plain := !strings.ContainsAny(operation.replacement, "&\\")
	for match := range operation.substitutionMatches(ctx, line) {
		count++
		if count < first {
			continue
		}
		if count == first && plain && len(operation.replacement) >= match[1]-match[0] {
			output.Grow(len(line) - (match[1] - match[0]) + len(operation.replacement))
		}
		output.Write(line[end:match[0]])
		if plain {
			output.WriteString(operation.replacement)
		} else {
			literal = operation.writeReplacement(&output, line, match, literal)
		}
		end = match[1]
		if !operation.global {
			break
		}
	}
	if count < first || ctx.Err() != nil {
		return line, false
	}
	output.Write(line[end:])
	return output.Bytes(), true
}

func (operation sedOperation) writeReplacement(output *bytes.Buffer, line []byte, match []int, literal []byte) []byte {
	replacement := sedCaseWriter{output: output}
	flushLiteral := func() {
		replacement.write(literal)
		literal = literal[:0]
	}
	for i := 0; i < len(operation.replacement); i++ {
		char := operation.replacement[i]
		switch {
		case char == '&':
			flushLiteral()
			replacement.write(line[match[0]:match[1]])
		case char == '\\' && i+1 < len(operation.replacement):
			i++
			char = operation.replacement[i]
			switch {
			case char >= '0' && char <= '9':
				flushLiteral()
				group := int(char-'0') * 2
				if group+1 < len(match) && match[group] >= 0 {
					replacement.write(line[match[group]:match[group+1]])
				}
			case char == 'U' || char == 'L' || char == 'E':
				flushLiteral()
				replacement.mode, replacement.next = char, 0
			case char == 'u' || char == 'l':
				flushLiteral()
				replacement.next = char
			default:
				if value, next, ok := sedCharacterEscape(operation.replacement, i); ok {
					literal = append(literal, byte(value))
					i = next - 1
				} else {
					literal = append(literal, char)
				}
			}
		default:
			literal = append(literal, char)
		}
	}
	flushLiteral()
	return literal
}

// sedCaseWriter applies GNU sed's \U, \L, \E, \u, and \l conversions to
// replacement text.
type sedCaseWriter struct {
	output *bytes.Buffer
	mode   byte // 'U', 'L', or 0 (or 'E') for unchanged text
	next   byte // 'u' or 'l' converts the next character only
}

func (w *sedCaseWriter) write(text []byte) {
	if w.next == 0 && w.mode != 'U' && w.mode != 'L' {
		w.output.Write(text)
		return
	}
	for len(text) > 0 {
		r, width := utf8.DecodeRune(text)
		chunk := text[:width]
		text = text[width:]
		if r == utf8.RuneError && width <= 1 {
			w.output.Write(chunk)
			w.next = 0
			continue
		}
		switch {
		case w.next == 'u' || w.next == 0 && w.mode == 'U':
			r = unicode.ToUpper(r)
		case w.next == 'l' || w.next == 0 && w.mode == 'L':
			r = unicode.ToLower(r)
		}
		w.next = 0
		w.output.WriteRune(r)
	}
}
