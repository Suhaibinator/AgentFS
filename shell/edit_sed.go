package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

type sedAddress struct {
	line       int
	last       bool
	pattern    *regexp.Regexp
	expression bool
}

func (address sedAddress) matches(line []byte, number int, last bool, previous **regexp.Regexp) (bool, error) {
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
	pattern     *regexp.Regexp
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
		for _, name := range paths {
			if name == "-" {
				return usageErrorf("-i requires a file path")
			}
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
					} else if char != delimiter && unsupportedSedReplacementEscape(char, operation.replacement[i+1:]) {
						return nil, fmt.Errorf("unsupported sed replacement escape \\%c", char)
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

// Case conversion and numeric escapes are dialect-specific. Literal escaped
// letters without a numeric suffix retain their ordinary replacement meaning.
func unsupportedSedReplacementEscape(char byte, rest string) bool {
	switch char {
	case '0', 'L', 'l', 'U', 'u', 'E':
		return true
	case 'x':
		return rest != "" && strings.ContainsRune("0123456789abcdefABCDEF", rune(rest[0]))
	case 'o':
		return rest != "" && rest[0] >= '0' && rest[0] <= '7'
	case 'd':
		return rest != "" && rest[0] >= '0' && rest[0] <= '9'
	}
	return false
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

func sedField(value string, delimiter byte, replacement bool) (string, string, error) {
	var field strings.Builder
	for i := 0; i < len(value); i++ {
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

func sedRegexp(value string, extended bool) (*regexp.Regexp, error) {
	if value == "" {
		return nil, nil
	}
	if !extended {
		value = basicRegexp(value)
	}
	pattern, err := regexp.Compile(value)
	if err == nil {
		pattern.Longest()
	}
	return pattern, err
}

func resolveSedRegexp(pattern *regexp.Regexp, previous **regexp.Regexp) (*regexp.Regexp, error) {
	if pattern != nil {
		*previous = pattern
	}
	if *previous == nil {
		return nil, errors.New("sed: no previous regular expression")
	}
	return *previous, nil
}

// basicRegexp translates common POSIX basic operators into Go regexp syntax.
func basicRegexp(value string) string {
	var expression strings.Builder
	branchStart, atom := true, false
	for i := 0; i < len(value); i++ {
		char := value[i]
		switch {
		case char == '[':
			end := basicClassEnd(value, i)
			expression.WriteString(value[i:end])
			i = end - 1
			atom = true
		case char == '\\' && i+1 < len(value):
			i++
			char = value[i]
			switch char {
			case '(', '|':
				expression.WriteByte(char)
				branchStart, atom = true, false
				continue
			case '+', '?':
				if !atom {
					expression.WriteByte('\\')
				}
			case ')', '{', '}':
			default:
				expression.WriteByte('\\')
			}
			expression.WriteByte(char)
			atom = true
		default:
			switch char {
			case '^':
				if !branchStart {
					expression.WriteByte('\\')
					atom = true
				}
			case '$':
				rest := value[i+1:]
				if rest != "" && !strings.HasPrefix(rest, `\)`) && !strings.HasPrefix(rest, `\|`) {
					expression.WriteByte('\\')
					atom = true
				}
			case '*':
				if !atom {
					expression.WriteByte('\\')
				}
				atom = true
			default:
				if strings.ContainsRune("()+?{}|", rune(char)) {
					expression.WriteByte('\\')
				}
				atom = true
			}
			expression.WriteByte(char)
		}
		branchStart = false
	}
	return expression.String()
}

func basicClassEnd(value string, start int) int {
	i := start + 1
	if i < len(value) && value[i] == '^' {
		i++
	}
	if i < len(value) && value[i] == ']' {
		i++
	}
	for i < len(value) {
		switch {
		case value[i] == ']':
			return i + 1
		case value[i] == '\\' && i+1 < len(value):
			i++
		case strings.HasPrefix(value[i:], "[:"):
			if end := strings.Index(value[i+2:], ":]"); end >= 0 {
				i += end + 3
			}
		}
		i++
	}
	return i
}

func runSed(ctx context.Context, c *Call, paths []string, operations []sedOperation, quiet bool) error {
	ranges := make([]bool, len(operations))
	lineNumber := 0
	var previous *regexp.Regexp
	process := func(raw string, last bool) error {
		lineNumber++
		line := []byte(strings.TrimSuffix(raw, "\n"))
		ending := ""
		if !last || strings.HasSuffix(raw, "\n") {
			ending = "\n"
		}
		writeLine := func() error {
			return writeText(c.Stdout, string(line)+ending)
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
		for i := 0; i < len(operation.replacement); i++ {
			char := operation.replacement[i]
			switch {
			case char == '&':
				output.Write(line[match[0]:match[1]])
			case char == '\\' && i+1 < len(operation.replacement):
				i++
				char = operation.replacement[i]
				if char >= '1' && char <= '9' {
					group := int(char-'0') * 2
					if group+1 < len(match) && match[group] >= 0 {
						output.Write(line[match[group]:match[group+1]])
					}
				} else {
					switch char {
					case 'n':
						char = '\n'
					case 'r':
						char = '\r'
					case 't':
						char = '\t'
					}
					output.WriteByte(char)
				}
			default:
				output.WriteByte(char)
			}
		}
		end = match[1]
	}
	output.Write(line[end:])
	return output.Bytes(), true
}
