package shell

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// Like GNU xargs, account for the utility name, its fixed arguments and
// one terminating NUL per argument. Never size a buffer from -n.
const xargsMaxBytes = 128 << 10

type xargsOptions struct {
	null, noRun bool
	maxArgs     int
	replace     string
}

func parseXargs(c *Call) (xargsOptions, []string, error) {
	var o xargsOptions
	args := c.Args
	// Stop option processing at the utility. Every following argument,
	// including options for the utility, is part of the fixed template.
	for len(args) != 0 && len(args[0]) > 1 && args[0][0] == '-' {
		arg := args[0]
		args = args[1:]
		if arg == "--" {
			break
		}
		if strings.HasPrefix(arg, "--") {
			name, value, attached := strings.Cut(arg, "=")
			switch {
			case arg == "--null":
				arg = "-0"
			case arg == "--no-run-if-empty":
				arg = "-r"
			case arg == "--replace":
				arg = "-I{}"
			case name == "--replace" && value != "":
				arg = "-I" + value
			case name == "--max-args" && (!attached || value != ""):
				arg = "-n" + value
			default:
				return o, nil, usageErrorf("unsupported option %q", arg)
			}
		}
		for i := 1; i < len(arg); i++ {
			opt := arg[i]
			switch opt {
			case '0':
				o.null = true
			case 'r':
				o.noRun = true
			case 'n', 'I':
				value := arg[i+1:]
				if value == "" && len(args) > 0 {
					value, args = args[0], args[1:]
				}
				if value == "" {
					return o, nil, usageErrorf("-%c requires a nonempty value", opt)
				}
				if err := o.setBatching(c, opt, value); err != nil {
					return o, nil, err
				}
				i = len(arg)
			default:
				return o, nil, usageErrorf("unsupported option -%c", opt)
			}
		}
	}
	if len(args) == 0 {
		args = []string{"echo"}
	}
	return o, args, nil
}

// GNU xargs lets the last batching option win, except for the redundant
// -n1 following -I.
func (o *xargsOptions) setBatching(c *Call, opt byte, value string) error {
	if opt == 'I' {
		if o.maxArgs > 0 {
			if err := writeText(c.Stderr, "xargs: warning: options --max-args and --replace/-I/-i are mutually exclusive, ignoring previous --max-args value\n"); err != nil {
				return err
			}
		}
		o.maxArgs, o.replace = 0, value
		return nil
	}
	digits := strings.TrimPrefix(strings.TrimLeft(value, " \t\r\n\f\v"), "+")
	n, err := strconv.ParseUint(digits, 10, 64)
	if n == 0 || err != nil && (!errors.Is(err, strconv.ErrRange) || strings.Trim(digits, "0123456789") != "") {
		return usageErrorf("-n requires a positive integer, got %q", value)
	}
	if o.replace != "" {
		if n == 1 {
			return nil
		}
		if err := writeText(c.Stderr, "xargs: warning: options --replace and --max-args/-n are mutually exclusive, ignoring previous --replace value\n"); err != nil {
			return err
		}
	}
	o.maxArgs, o.replace = int(min(n, xargsMaxBytes)), ""
	return nil
}

var (
	errXargsTooLong = errors.New("argument line too long")
	errXargsSingle  = errors.New("unmatched single quote; by default quotes are special to xargs unless you use the -0 option")
	errXargsDouble  = errors.New("unmatched double quote; by default quotes are special to xargs unless you use the -0 option")
)

type xargsReader struct {
	in   *bufio.Reader
	word []byte
	opts xargsOptions
}

// next reads an argument without interpreting any shell syntax. Backslashes
// quote a single byte outside quotes, and are literal inside either kind.
// With -I, unquoted blanks after the first byte belong to the argument.
func (r *xargsReader) next() (string, error) {
	r.word = r.word[:0]
	var quote byte
	var escaped, started bool
	for {
		b, err := r.in.ReadByte()
		if err != nil && err != io.EOF {
			return "", err
		}
		// An empty quoted argument counts when followed by a separator,
		// but GNU xargs discards an empty word at EOF, even inside a quote.
		if err == io.EOF && len(r.word) == 0 {
			return "", io.EOF
		}
		if quote != 0 && (err == io.EOF || b == '\n') {
			if quote == '\'' {
				return "", errXargsSingle
			}
			return "", errXargsDouble
		}
		if err == io.EOF {
			break
		}
		if r.opts.null {
			if b == 0 {
				break
			}
		} else {
			switch {
			case b == 0:
				// Never truncate a path and accidentally edit a different file.
				return "", errors.New("NUL byte in input. Use xargs -0 for NUL-separated arguments")
			case escaped:
				escaped = false
			case quote != 0:
				if b == quote {
					quote = 0
					continue
				}
			case !started && strings.IndexByte(" \t\r\n\v\f", b) >= 0:
				continue
			case b == '\\':
				started, escaped = true, true
				continue
			case b == '\'' || b == '"':
				started, quote = true, b
				continue
			case b == '\n' || r.opts.replace == "" && (b == ' ' || b == '\t'):
				return string(r.word), nil
			}
		}
		if len(r.word) >= xargsMaxBytes-1 {
			return "", errXargsTooLong
		}
		r.word = append(r.word, b)
		started = true
	}
	return string(r.word), nil
}

func xargsCommand(ctx context.Context, c *Call) error {
	if c.shell == nil {
		return errors.New("xargs requires a running shell")
	}
	opts, template, err := parseXargs(c)
	if err != nil {
		return err
	}
	available, replacements := xargsMaxBytes, 0
	for i, arg := range template {
		available -= len(arg) + 1
		if available < 0 {
			return errXargsTooLong
		}
		if i != 0 && opts.replace != "" {
			replacements += strings.Count(arg, opts.replace)
		}
	}
	// Only xargs reads the stream. Each target gets an empty standard
	// input, its own shell state, and the existing workspace and budgets.
	child := *c
	child.HasStdin = true
	ran, result := false, 0
	args := slices.Clone(template)
	remaining := available
	run := func() error {
		if !ran {
			if status, err := c.checkUtility(ctx, "xargs", template[0]); err != nil {
				return err
			} else if status != 0 {
				return Exit(status)
			}
			ran = true
		}
		child.Stdin = strings.NewReader("")
		status, err := child.invokeUtility(ctx, args)
		if err != nil {
			return err
		}
		if status == brokenPipeStatus {
			// invokeUtility translates a broken pipe into status 141. Stop
			// on actual closure, but treat an explicit exit 141 like any
			// other nonzero result from a registered command.
			if err := c.Flush(); err != nil {
				return err
			}
			if err := checked(c.Stderr).err; err != nil {
				return err
			}
		}
		if status == 255 {
			if _, err := fmt.Fprintf(c.Stderr, "xargs: %s: exited with status 255; aborting\n", template[0]); err != nil {
				return err
			}
			return Exit(124)
		}
		if status != 0 {
			result = 123
		}
		clear(args[len(template):])
		args = args[:len(template)]
		copy(args, template)
		remaining = available
		return nil
	}
	reader := xargsReader{in: bufio.NewReader(textContextReader{ctx, c.Stdin}), opts: opts}
	for {
		item, err := reader.next()
		if err == nil && opts.replace == "" && len(item)+1 > available {
			err = errXargsTooLong
		}
		if err != nil {
			// GNU xargs sees an empty input on a directory and reports
			// the stream error on close, after its usual empty invocation.
			directory := errors.Is(err, syscall.EISDIR)
			if directory {
				err = io.EOF
			}
			// On a malformed last word, GNU xargs still runs the complete
			// arguments accumulated before it. A read error stops immediately.
			if err != io.EOF && err != errXargsSingle && err != errXargsDouble && err != errXargsTooLong {
				return err
			}
			if len(args) > len(template) || err == io.EOF && !ran && !opts.noRun && opts.replace == "" {
				if err := run(); err != nil {
					return err
				}
			}
			if err != io.EOF {
				return err
			}
			if directory {
				return errors.New("error closing file")
			}
			return Exit(result)
		}
		if opts.replace != "" {
			// Check the expanded size before constructing even one argument.
			if growth := len(item) - len(opts.replace); growth > 0 && replacements > available/growth {
				return errXargsTooLong
			}
			for i := 1; i < len(template); i++ {
				args[i] = strings.ReplaceAll(template[i], opts.replace, item)
			}
			if err := run(); err != nil {
				return err
			}
			continue
		}
		if len(item)+1 > remaining {
			if err := run(); err != nil {
				return err
			}
		}
		args = append(args, item)
		remaining -= len(item) + 1
		if len(args)-len(template) == opts.maxArgs {
			if err := run(); err != nil {
				return err
			}
		}
	}
}
