package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type sedAddress struct {
	line       int
	last       bool
	pattern    *lineRegexp
	expression bool
}

func (address sedAddress) matches(line []byte, number int, last bool, previous **lineRegexp) (bool, error) {
	switch {
	case address.line > 0:
		return address.line == number, nil
	case address.last:
		return last, nil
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
	pattern     *lineRegexp
	replacement string
	maxGroup    int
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
	var operations []sedOperation
	for _, expression := range expressions {
		parsed, err := parseSed(expression, extended)
		if err != nil {
			return usageErrorf("%v", err)
		}
		operations = append(operations, parsed...)
	}
	if inPlace {
		if len(paths) == 0 {
			return usageErrorf("-i requires at least one file")
		}
		if slices.Contains(paths, "-") {
			return usageErrorf("-i requires a file path")
		}
		return atomicEdit(c, func() error {
			for _, name := range paths {
				data, err := c.FS.ReadFile(ctx, name)
				if err != nil {
					return err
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

func parseSed(script string, extended bool) ([]sedOperation, error) {
	var operations []sedOperation
	for {
		script = strings.TrimLeft(script, " \t\n;")
		if script == "" {
			return operations, nil
		}
		var operation sedOperation
		address, rest, err := parseSedAddress(script, extended)
		if err != nil {
			return nil, err
		}
		operation.address = address
		script = strings.TrimLeft(rest, " \t")
		if script != "" && script[0] == ',' {
			if address == (sedAddress{}) {
				return nil, errors.New("missing start of sed range")
			}
			end, rest, err := parseSedAddress(strings.TrimLeft(script[1:], " \t"), extended)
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
			operation.pattern, err = sedRegexp(pattern, extended)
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
			for script != "" && (script[0] == 'g' || script[0] == 'p') {
				if script[0] == 'g' && operation.global {
					return nil, errors.New("repeated sed substitution flag 'g'")
				}
				operation.global = operation.global || script[0] == 'g'
				operation.print = operation.print || script[0] == 'p'
				script = script[1:]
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

func parseSedAddress(script string, extended bool) (sedAddress, string, error) {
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
		address.pattern, err = sedRegexp(pattern, extended)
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

func sedRegexp(value string, extended bool) (*lineRegexp, error) {
	if value == "" {
		return nil, nil
	}
	translated, err := translatePOSIX(value, posixDialect{extended: extended, sed: true, backreferenceHint: "Spell out the repeated text instead"})
	if err != nil {
		return nil, err
	}
	pattern, err := compileLineRegexp(translated, asciiWordRune)
	if err == nil {
		pattern.Longest()
	}
	return pattern, err
}

func resolveSedRegexp(pattern *lineRegexp, previous **lineRegexp) (*lineRegexp, error) {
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
	var previous *lineRegexp
	process := func(raw string, last bool) error {
		lineNumber++
		line := []byte(strings.TrimSuffix(raw, "\n"))
		ending := ""
		if !last || strings.HasSuffix(raw, "\n") {
			ending = "\n"
		}
		// GNU sed ends each output of an unterminated last line with a
		// newline when more output follows it.
		writeLine := func() error {
			text := string(line) + ending
			if missingNewline {
				text = "\n" + text
			}
			missingNewline = ending == ""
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
					ranges[j] = !last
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
				line, changed = operation.substitute(line)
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

	// Keep one input line pending so $ works across empty files and boundaries.
	var pending string
	err := readTextInputs(ctx, c, paths, "sed", func(_ string, r io.Reader) error {
		return textLines(ctx, r, func(line string) error {
			if pending != "" {
				if err := process(pending, false); err != nil {
					return err
				}
			}
			pending = line
			return nil
		})
	})
	if (err != nil && err != Exit(1)) || pending == "" {
		return err
	}
	if processErr := process(pending, true); processErr != nil {
		return processErr
	}
	return err
}

func (operation sedOperation) substitute(line []byte) ([]byte, bool) {
	limit := 1
	if operation.global {
		limit = -1
	}
	matches := operation.pattern.FindAllSubmatchIndex(line, limit)
	if len(matches) == 0 {
		return line, false
	}
	var output bytes.Buffer
	end := 0
	for _, match := range matches {
		output.Write(line[end:match[0]])
		replacement := sedCaseWriter{output: &output}
		for i := 0; i < len(operation.replacement); i++ {
			char := operation.replacement[i]
			switch {
			case char == '&':
				replacement.write(line[match[0]:match[1]])
			case char == '\\' && i+1 < len(operation.replacement):
				i++
				char = operation.replacement[i]
				switch {
				case char >= '0' && char <= '9':
					group := int(char-'0') * 2
					if group+1 < len(match) && match[group] >= 0 {
						replacement.write(line[match[group]:match[group+1]])
					}
				case char == 'U' || char == 'L' || char == 'E':
					replacement.mode, replacement.next = char, 0
				case char == 'u' || char == 'l':
					replacement.next = char
				default:
					if r, next, ok := sedCharacterEscape(operation.replacement, i); ok {
						replacement.write([]byte(string(r)))
						i = next - 1
					} else {
						replacement.write([]byte{char})
					}
				}
			default:
				replacement.write([]byte{char})
			}
		}
		end = match[1]
	}
	output.Write(line[end:])
	return output.Bytes(), true
}

// sedCaseWriter applies GNU sed's \U, \L, \E, \u, and \l conversions to
// replacement text.
type sedCaseWriter struct {
	output *bytes.Buffer
	mode   byte // 'U', 'L', or 0 (or 'E') for unchanged text
	next   byte // 'u' or 'l' converts the next character only
}

func (w *sedCaseWriter) write(text []byte) {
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
