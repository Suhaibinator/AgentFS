package shell

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

type savedVariable struct {
	value   string
	present bool
}

func restoreVariables(env map[string]string, saved map[string]savedVariable) {
	for name, variable := range saved {
		if variable.present {
			env[name] = variable.value
		} else {
			delete(env, name)
		}
	}
}

func localBuiltin(_ context.Context, c *Call) error {
	if c.shell.locals == nil {
		return usageErrorf("only available in a function")
	}
	args := c.Args
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	env := c.FS.State.Env
	if len(args) == 0 {
		for _, name := range slices.Sorted(maps.Keys(c.shell.locals)) {
			if _, err := fmt.Fprintf(c.Stdout, "%s=%s\n", name, env[name]); err != nil {
				return err
			}
		}
		return nil
	}
	for _, arg := range args {
		name, _, _ := strings.Cut(arg, "=")
		if !validName(name) {
			return usageErrorf("%q is not a valid variable name", name)
		}
	}
	for _, arg := range args {
		name, value, assigned := strings.Cut(arg, "=")
		if _, declared := c.shell.locals[name]; !declared {
			if outside, prefixed := c.temporaryAssignments[name]; prefixed {
				c.shell.locals[name] = outside
			} else {
				previous, present := env[name]
				c.shell.locals[name] = savedVariable{previous, present}
				// A new local without an initializer shadows the outer
				// variable with an unset value in Bash.
				delete(env, name)
			}
		}
		if assigned {
			env[name] = value
		}
		delete(c.temporaryAssignments, name)
	}
	return nil
}

func readBuiltin(ctx context.Context, c *Call) error {
	args := c.Args
	raw := false
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		option := args[0]
		args = args[1:]
		if option == "--" {
			break
		}
		if option != "-r" {
			return usageErrorf("unsupported option %q", option)
		}
		raw = true
	}
	for _, name := range args {
		if !validName(name) {
			return usageErrorf("%q is not a valid variable name", name)
		}
	}
	line, complete, err := readLine(ctx, c.Stdin, c.shell.limit, raw)
	if err != nil {
		return err
	}
	env := c.FS.State.Env
	if len(args) == 0 {
		env["REPLY"] = readString(line)
		delete(c.temporaryAssignments, "REPLY")
	} else {
		ifs, ok := env["IFS"]
		if !ok {
			ifs = " \t\n"
		}
		readFields(env, args, line, ifs)
		for _, name := range args {
			delete(c.temporaryAssignments, name)
		}
	}
	if !complete {
		return Exit(1)
	}
	return nil
}

type readByte struct {
	value   byte
	escaped bool
}

// Read one logical line without reading ahead. The same stream can be used by
// the next iteration, another read invocation, or an ordinary shell command.
func readLine(ctx context.Context, input io.Reader, limit int, raw bool) ([]readByte, bool, error) {
	read := func() (byte, error) {
		var one [1]byte
		_, err := io.ReadFull(input, one[:])
		return one[0], err
	}
	if input, ok := input.(io.ByteReader); ok {
		read = input.ReadByte
	}
	var line []readByte
	escaped := false
	for consumed := 0; ; consumed++ {
		if consumed%4096 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
		}
		b, err := read()
		if errors.Is(err, io.EOF) {
			return line, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		if b == '\n' && !escaped {
			return line, true, nil
		}
		if consumed == limit {
			return nil, false, fmt.Errorf("%w: read input line exceeds %d bytes", ErrIntermediateLimit, limit)
		}
		switch {
		case b == 0:
			continue
		case escaped:
			if b != '\n' {
				line = append(line, readByte{b, true})
			}
			escaped = false
		case b == '\\' && !raw:
			escaped = true
		default:
			line = append(line, readByte{value: b})
		}
	}
}

func readString(line []readByte) string {
	var value strings.Builder
	value.Grow(len(line))
	for _, b := range line {
		value.WriteByte(b.value)
	}
	return value.String()
}

func readFields(env map[string]string, names []string, line []readByte, ifs string) {
	var delimiters [256]bool
	for i := range len(ifs) {
		delimiters[ifs[i]] = true
	}
	isSeparator := func(b readByte) bool { return !b.escaped && delimiters[b.value] }
	isSpace := func(b readByte) bool {
		return isSeparator(b) && (b.value == ' ' || b.value == '\t' || b.value == '\n')
	}
	for len(line) > 0 && isSpace(line[0]) {
		line = line[1:]
	}
	for i, name := range names {
		// A run of IFS whitespace and an adjacent non-whitespace separator
		// form one delimiter. Consecutive non-whitespace separators can
		// produce empty fields.
		fieldEnd := 0
		for fieldEnd < len(line) && !isSeparator(line[fieldEnd]) {
			fieldEnd++
		}
		next := fieldEnd
		for next < len(line) && isSpace(line[next]) {
			next++
		}
		if next < len(line) && isSeparator(line[next]) {
			next++
			for next < len(line) && isSpace(line[next]) {
				next++
			}
		}
		if i == len(names)-1 && next < len(line) {
			// When fields outnumber names, the final name receives the
			// unconsumed text, including its intervening separators.
			fieldEnd = len(line)
			for fieldEnd > 0 && isSpace(line[fieldEnd-1]) {
				fieldEnd--
			}
		}
		env[name] = readString(line[:fieldEnd])
		line = line[next:]
	}
}
