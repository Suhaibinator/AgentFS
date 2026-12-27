package shell

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"
)

type savedVariable struct {
	value       string
	present     bool
	implicitPWD bool
}

func (r *runner) saveVariable(name string) savedVariable {
	state := r.fsys.State
	value, present := state.Env[name]
	if name == "PWD" && !present && !r.localPWD {
		// A function can change the actual directory while its local PWD
		// hides the caller's value. Remember that value independently.
		return savedVariable{value: state.Cwd, implicitPWD: true}
	}
	return savedVariable{value: value, present: present}
}

func (r *runner) restoreVariables(saved map[string]savedVariable) {
	state := r.fsys.State
	for name, variable := range saved {
		if variable.present || variable.implicitPWD && variable.value != state.Cwd {
			state.Env[name] = variable.value
		} else {
			delete(state.Env, name)
		}
	}
}

func localBuiltin(_ context.Context, c *Call) error {
	if c.shell == nil || c.shell.locals == nil {
		if err := writeText(c.Stderr, c.bashLocation()+": local: can only be used in a function\n"); err != nil {
			return err
		}
		return Exit(1)
	}
	args := c.Args
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	} else if len(args) > 0 && strings.HasPrefix(args[0], "-") {
		return usageErrorf("unsupported option %q", args[0])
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
	// A bad identifier sets the status but leaves the valid declarations
	// on either side of it in effect for the rest of the function.
	var status error
	copiedAssignments := false
	for _, arg := range args {
		name, value, assigned := strings.Cut(arg, "=")
		if !validName(name) {
			if err := c.invalidIdentifier("local", arg); err != nil {
				return err
			}
			status = Exit(1)
			continue
		}
		outside, prefixed := c.temporaryAssignments[name]
		if _, declared := c.shell.locals[name]; !declared {
			if prefixed {
				c.shell.locals[name] = outside
			} else {
				c.shell.locals[name] = c.shell.saveVariable(name)
				// A new local normally shadows the outer variable with an
				// unset value. Assignments preceding the function call are
				// already local to that invocation, so retain their value.
				if _, prefixed := c.shell.functionAssignments[name]; !prefixed {
					delete(env, name)
				}
			}
			if name == "PWD" {
				c.shell.localPWD = true
			}
		}
		if assigned {
			env[name] = value
		}
		// In "v=value local v", the new binding hides any function
		// prefix from nested local declarations. A caller or its restore
		// step may still need the original map.
		if _, inherited := c.shell.functionAssignments[name]; prefixed && inherited {
			if !copiedAssignments {
				c.shell.functionAssignments = maps.Clone(c.shell.functionAssignments)
				copiedAssignments = true
			}
			delete(c.shell.functionAssignments, name)
		}
		delete(c.temporaryAssignments, name)
	}
	return status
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
	if errors.Is(err, syscall.EISDIR) {
		if err := writeText(c.Stderr, c.bashLocation()+": read: read error: 0: Is a directory\n"); err != nil {
			return err
		}
		return Exit(1)
	}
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
	var multibyte map[rune]bool
	if usesUTF8Locale(env) {
		for _, r := range ifs {
			if r >= utf8.RuneSelf {
				if multibyte == nil {
					multibyte = make(map[rune]bool)
				}
				multibyte[r] = true
			}
		}
	}
	isSeparator := func(b readByte) bool { return !b.escaped && delimiters[b.value] }
	// Bash scans unquoted fields by character in a UTF-8 locale.
	// Escapes quote a single byte, and incomplete sequences retain the
	// byte semantics of the C locale.
	character := func(at int) (width int, separator bool) {
		b := line[at]
		if multibyte != nil && !b.escaped && b.value >= utf8.RuneSelf {
			var data [utf8.UTFMax]byte
			n := min(len(line)-at, len(data))
			for i := range n {
				data[i] = line[at+i].value
			}
			if r, width := utf8.DecodeRune(data[:n]); width > 1 {
				return width, multibyte[r]
			}
		}
		return 1, isSeparator(b)
	}
	isIFSSpace := func(value byte) bool {
		return delimiters[value] && (value == ' ' || value == '\t' || value == '\n')
	}
	isSpace := func(b readByte) bool { return !b.escaped && isIFSSpace(b.value) }
	for len(line) > 0 && isSpace(line[0]) {
		line = line[1:]
	}
	for i, name := range names {
		// A run of IFS whitespace and an adjacent non-whitespace separator
		// form one delimiter. Consecutive non-whitespace separators can
		// produce empty fields.
		fieldEnd, separatorSize := 0, 0
		for fieldEnd < len(line) {
			width, sep := character(fieldEnd)
			if sep {
				separatorSize = width
				break
			}
			fieldEnd += width
		}
		next := fieldEnd + separatorSize
		for next < len(line) && isSpace(line[next]) {
			next++
		}
		// The extra separator after IFS whitespace is consumed as one
		// byte even when its leading byte starts a multibyte delimiter.
		if next < len(line) && isSpace(line[fieldEnd]) && isSeparator(line[next]) {
			next++
			for next < len(line) && isSpace(line[next]) {
				next++
			}
		}
		if i == len(names)-1 && next < len(line) {
			// When fields outnumber names, the final name receives the
			// unconsumed text, including its intervening separators. Bash
			// trims trailing IFS whitespace after unescaping this remainder.
			fieldEnd = len(line)
			for fieldEnd > 0 && isIFSSpace(line[fieldEnd-1].value) {
				fieldEnd--
			}
		}
		env[name] = readString(line[:fieldEnd])
		line = line[next:]
	}
}
