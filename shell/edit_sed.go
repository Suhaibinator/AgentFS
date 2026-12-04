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
	line    int
	last    bool
	pattern *regexp.Regexp
}

func (address sedAddress) matches(line []byte, number int, last bool) bool {
	switch {
	case address.line > 0:
		return address.line == number
	case address.last:
		return last
	case address.pattern != nil:
		return address.pattern.Match(line)
	default:
		return true
	}
}

type sedOperation struct {
	address     sedAddress
	end         *sedAddress
	command     byte
	pattern     *regexp.Regexp
	replacement string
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
			paths = c.Args[i+1:]
			break parse
		case strings.HasPrefix(arg, "-") && len(arg) > 1:
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'i':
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
							return errors.New("sed -e requires an expression")
						}
						expressions = append(expressions, c.Args[i])
					}
					j = len(arg)
				default:
					return fmt.Errorf("unsupported sed option -%c", arg[j])
				}
			}
		default:
			paths = c.Args[i:]
			break parse
		}
	}
	if len(expressions) == 0 {
		if len(paths) == 0 {
			return errors.New("sed requires an expression")
		}
		expressions, paths = paths[:1], paths[1:]
	}
	var operations []sedOperation
	for _, expression := range expressions {
		parsed, err := parseSed(expression, extended)
		if err != nil {
			return err
		}
		operations = append(operations, parsed...)
	}
	if inPlace {
		if len(paths) == 0 {
			return errors.New("sed -i requires at least one file")
		}
		for _, name := range paths {
			if name == "-" {
				return errors.New("sed -i requires a file path")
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
			pattern, rest, err := sedField(script[1:], delimiter)
			if err != nil {
				return nil, err
			}
			operation.pattern, err = sedRegexp(pattern, extended)
			if err != nil {
				return nil, err
			}
			operation.replacement, script, err = sedField(rest, delimiter)
			if err != nil {
				return nil, err
			}
			for script != "" && (script[0] == 'g' || script[0] == 'p') {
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
		pattern, rest, err := sedField(script[1:], '/')
		if err != nil {
			return address, "", err
		}
		address.pattern, err = sedRegexp(pattern, extended)
		if err != nil {
			return address, "", err
		}
		script = rest
	}
	return address, script, nil
}

func sedField(value string, delimiter byte) (string, string, error) {
	var field strings.Builder
	for i := 0; i < len(value); i++ {
		switch value[i] {
		case delimiter:
			return field.String(), value[i+1:], nil
		case '\\':
			if i+1 < len(value) {
				i++
				if value[i] != delimiter {
					field.WriteByte('\\')
				}
			}
		}
		field.WriteByte(value[i])
	}
	return "", "", errors.New("unterminated sed expression")
}

func sedRegexp(value string, extended bool) (*regexp.Regexp, error) {
	if !extended {
		value = basicRegexp(value)
	}
	pattern, err := regexp.Compile(value)
	if err == nil {
		pattern.Longest()
	}
	return pattern, err
}

// basicRegexp translates common POSIX basic operators into Go regexp syntax.
func basicRegexp(value string) string {
	var expression strings.Builder
	inClass := false
	for i := 0; i < len(value); i++ {
		char := value[i]
		if char == '\\' && i+1 < len(value) {
			i++
			char = value[i]
			if inClass || !strings.ContainsRune("()+?{}|", rune(char)) {
				expression.WriteByte('\\')
			}
		} else if char == '[' {
			inClass = true
		} else if char == ']' {
			inClass = false
		} else if !inClass && strings.ContainsRune("()+?{}|", rune(char)) {
			expression.WriteByte('\\')
		}
		expression.WriteByte(char)
	}
	return expression.String()
}

func runSed(ctx context.Context, c *Call, paths []string, operations []sedOperation, quiet bool) error {
	ranges := make([]bool, len(operations))
	lineNumber := 0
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
			if !inRange && !operation.address.matches(line, lineNumber, last) {
				continue
			}
			if operation.end != nil {
				end := *operation.end
				switch {
				case end.line > 0:
					ranges[j] = lineNumber < end.line
				case end.last:
					ranges[j] = !last
				default:
					ranges[j] = !inRange || !end.pattern.Match(line)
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
	err := textInputs(ctx, c, paths, func(_ string, r io.Reader) error {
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
	if err != nil || pending == "" {
		return err
	}
	return process(pending, true)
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
