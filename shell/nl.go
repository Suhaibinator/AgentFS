package shell

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
)

// A section marker is the delimiter repeated one, two or three times.
const (
	nlFooter = 1
	nlBody   = 2
	nlHeader = 3
)

type nlStyle struct {
	mode    byte
	pattern *lineRegexp
}

type nlOptions struct {
	styles            [4]nlStyle
	delimiter         string
	keepNumber        bool
	joinBlanks        uint64
	start, increment  int64
	width             int
	format, separator string
}

func parseNLOptions(c *Call) (nlOptions, []string, error) {
	o := nlOptions{
		styles:    [4]nlStyle{nlFooter: {mode: 'n'}, nlBody: {mode: 't'}, nlHeader: {mode: 'n'}},
		delimiter: "\\:", joinBlanks: 1, start: 1, increment: 1, width: 6, format: "rn", separator: "\t",
	}
	paths, err := parseTextOptions(c.Args, map[string]string{
		"--body-numbering": "-b", "--footer-numbering": "-f", "--header-numbering": "-h",
		"--section-delimiter": "-d", "--no-renumber": "-p", "--join-blank-lines": "-l",
		"--line-increment": "-i", "--starting-line-number": "-v", "--number-width": "-w",
		"--number-format": "-n", "--number-separator": "-s",
	}, []string{"-b", "-f", "-h", "-d", "-l", "-i", "-v", "-w", "-n", "-s"}, func(option, value string) error {
		switch option {
		case "-b", "-f", "-h":
			section := map[string]int{"-b": nlBody, "-f": nlFooter, "-h": nlHeader}[option]
			switch {
			case value == "a" || value == "t" || value == "n":
				o.styles[section] = nlStyle{mode: value[0]}
			case strings.HasPrefix(value, "p"):
				utf8Locale := c.FS == nil || usesUTF8Locale(c.FS.State.Env)
				expr, err := translatePOSIX(value[1:], posixDialect{
					byteMode: !utf8Locale, unicodeClasses: utf8Locale, backreferenceHint: "Spell out the repeated text instead",
				})
				if err != nil {
					return usageErrorf("%v", err)
				}
				pattern, err := compilePOSIXLineRegexp(expr, utf8Locale)
				if err != nil {
					return usageErrorf("%v", err)
				}
				o.styles[section] = nlStyle{mode: 'p', pattern: pattern}
			default:
				return usageErrorf("invalid numbering style %q", value)
			}
		case "-d":
			if o.delimiter == "" { // An earlier -d '' disabled section matching.
				break
			}
			// A single byte replaces only the first delimiter byte.
			if len(value) == 1 && len(o.delimiter) > 1 {
				value += o.delimiter[1:]
			}
			o.delimiter = value
		case "-p":
			o.keepNumber = true
		case "-s":
			o.separator = value
		case "-n":
			if value != "rn" && value != "ln" && value != "rz" {
				return usageErrorf("invalid line numbering format %q", value)
			}
			o.format = value
		case "-l":
			number := strings.TrimLeft(value, " \t\r\n\v\f")
			unsigned := number
			if len(number) != 0 && (number[0] == '+' || number[0] == '-') {
				unsigned = number[1:]
			}
			n, err := strconv.ParseUint(unsigned, 10, 64)
			if err != nil || n != 0 && strings.HasPrefix(number, "-") {
				return usageErrorf("invalid blank line count %q", value)
			}
			o.joinBlanks = max(1, n)
		case "-i", "-v", "-w":
			n, err := strconv.ParseInt(strings.TrimLeft(value, " \t\r\n\v\f"), 10, 64)
			if err != nil {
				return usageErrorf("invalid number %q for %s", value, option)
			}
			switch option {
			case "-i":
				o.increment = n
			case "-v":
				o.start = n
			case "-w":
				if n <= 0 || n > maxExpansionBytes {
					return usageErrorf("number width must be between 1 and %d", maxExpansionBytes)
				}
				o.width = int(n)
			}
		default:
			return usageErrorf("unsupported option %q", option)
		}
		return nil
	})
	return o, paths, err
}

func nlCommand(ctx context.Context, c *Call) error {
	o, paths, err := parseNLOptions(c)
	if err != nil {
		return err
	}
	// Numbering, the active section and blank-line groups carry across
	// operands. An overflow matters only when the next number is printed.
	number, overflow := o.start, false
	style := o.styles[nlBody]
	var blanks uint64
	markers := bytes.Repeat([]byte(o.delimiter), 3)
	empty := bytes.Repeat([]byte(" "), o.width+len(o.separator))
	padding := empty[:o.width]
	if o.format == "rz" {
		padding = bytes.Repeat([]byte("0"), o.width)
	}
	out := bufio.NewWriter(c.Stdout)
	var prefix []byte
	visit := func(record []byte) error {
		line := bytes.TrimSuffix(record, []byte("\n"))
		if n := len(o.delimiter); n > 0 && len(line) > 0 && len(line) <= len(markers) &&
			len(line)%n == 0 && bytes.Equal(line, markers[:len(line)]) {
			style = o.styles[len(line)/n]
			if !o.keepNumber {
				number, overflow = o.start, false
			}
			return writeText(c.Stdout, "\n")
		}
		var numbered bool
		switch style.mode {
		case 'a':
			if len(line) == 0 {
				blanks++
			}
			numbered = len(line) != 0 || blanks == o.joinBlanks
			if numbered {
				blanks = 0
			}
		case 't':
			numbered = len(line) != 0
		case 'p':
			numbered = style.pattern.matchContext(ctx, line)
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		field := empty
		if numbered {
			if overflow {
				return errors.New("line number overflow")
			}
			prefix = o.numberPrefix(prefix[:0], number, padding)
			field = prefix
			next := number + o.increment
			overflow = o.increment > 0 && next < number || o.increment < 0 && next > number
			number = next
		}
		if _, err := out.Write(field); err != nil {
			return err
		}
		if _, err := out.Write(line); err != nil {
			return err
		}
		if err := out.WriteByte('\n'); err != nil {
			return err
		}
		return out.Flush()
	}
	return readTextInputs(ctx, c, paths, "nl", func(name string, r io.Reader) error {
		return textRecords(ctx, r, '\n', name == "-" && !c.HasStdin, visit)
	})
}

func (o *nlOptions) numberPrefix(dst []byte, n int64, padding []byte) []byte {
	var buf [20]byte
	digits := strconv.AppendInt(buf[:0], n, 10)
	pad := padding[:max(0, o.width-len(digits))]
	if o.format == "ln" {
		dst = append(dst, digits...)
		dst = append(dst, pad...)
	} else {
		if o.format == "rz" && n < 0 {
			dst = append(dst, '-')
			digits = digits[1:]
		}
		dst = append(dst, pad...)
		dst = append(dst, digits...)
	}
	return append(dst, o.separator...)
}
