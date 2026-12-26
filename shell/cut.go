package shell

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
)

// cutRange is a zero-based, half-open interval. An open end never requires
// allocating or iterating up to the largest position in the list.
type cutRange struct{ start, end uint64 }

func cutRanges(list string, complement bool) ([]cutRange, error) {
	var ranges []cutRange
	for {
		i := strings.IndexAny(list, ", \t")
		item := list
		if i >= 0 {
			item, list = list[:i], list[i+1:]
		}
		left, right, interval := strings.Cut(item, "-")
		first, last := uint64(1), uint64(math.MaxUint64)
		if left == "" && right == "" {
			return nil, usageErrorf("expected a position or range in LIST")
		}
		if left != "" {
			n, err := strconv.ParseUint(left, 10, 64)
			if err != nil || n == 0 || n == math.MaxUint64 {
				return nil, usageErrorf("invalid position %q. Positions start at 1", left)
			}
			first = n
		}
		if !interval {
			last = first
		} else if right != "" {
			n, err := strconv.ParseUint(right, 10, 64)
			if err != nil || n < first || n == math.MaxUint64 {
				return nil, usageErrorf("invalid range %q", item)
			}
			last = n
		}
		ranges = append(ranges, cutRange{first - 1, last})
		if i < 0 {
			break
		}
	}
	slices.SortFunc(ranges, func(a, b cutRange) int { return cmp.Compare(a.start, b.start) })
	// GNU cut coalesces overlapping ranges, but prints --output-delimiter
	// between adjacent byte ranges. Complemented ranges are the gaps.
	result := ranges[:0]
	var end uint64
	for _, r := range ranges {
		if complement {
			if r.start > end {
				result = append(result, cutRange{end, r.start})
			}
		} else if r.start >= end {
			result = append(result, r)
		} else if r.end > end {
			result[len(result)-1].end = r.end
		}
		end = max(end, r.end)
	}
	if complement && end < math.MaxUint64 {
		result = append(result, cutRange{end, math.MaxUint64})
	}
	return result, nil
}

type cutOptions struct {
	fields, suppress  bool
	delim, terminator byte
	outputDelim       []byte
	ranges            []cutRange
}

func cutCommand(ctx context.Context, c *Call) error {
	o := cutOptions{terminator: '\n'}
	var list string
	var haveList, haveDelim, complement bool
	paths, err := parseTextOptions(c.Args, map[string]string{
		"--bytes": "-b", "--characters": "-c", "--fields": "-f",
		"--delimiter": "-d", "--only-delimited": "-s", "--zero-terminated": "-z",
	}, []string{"-b", "-c", "-f", "-d", "--output-delimiter"}, func(option, value string) error {
		switch option {
		case "-b", "-c", "-f":
			if haveList {
				return usageErrorf("specify exactly one list with -b, -c or -f")
			}
			// In GNU coreutils 9.7, -c selects bytes even in a UTF-8 locale.
			haveList, o.fields, list = true, option == "-f", value
		case "-d":
			if len(value) > 1 {
				return usageErrorf("the delimiter must be a single byte")
			}
			haveDelim, o.delim = true, 0
			if value != "" {
				o.delim = value[0]
			}
		case "--output-delimiter":
			if value == "" {
				value = "\x00"
			}
			o.outputDelim = []byte(value)
		case "--complement":
			complement = true
		case "-s":
			o.suppress = true
		case "-z":
			o.terminator = 0
		case "-n": // Ignored by GNU cut.
		default:
			return usageErrorf("unsupported option %q", option)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !haveList {
		return usageErrorf("specify exactly one list with -b, -c or -f")
	}
	if !o.fields && (haveDelim || o.suppress) {
		return usageErrorf("-d and -s require -f")
	}
	if !haveDelim {
		o.delim = '\t'
	}
	if o.fields && o.outputDelim == nil {
		o.outputDelim = []byte{o.delim}
	}
	o.ranges, err = cutRanges(list, complement)
	if err != nil {
		return err
	}
	out := bufio.NewWriter(c.Stdout)
	return readTextInputs(ctx, c, paths, "cut", func(name string, r io.Reader) error {
		return o.filter(ctx, r, out, name == "-" && !c.HasStdin)
	})
}

func (o cutOptions) filter(ctx context.Context, r io.Reader, out *bufio.Writer, external bool) error {
	// If both delimiters are the same, each record is one field of a
	// single row spanning this file (e.g. cut -d "$newline" -f 2).
	wholeFile := o.fields && o.delim == o.terminator
	keepDelim := len(o.outputDelim) == 1 && o.outputDelim[0] == o.delim
	selectFirst := len(o.ranges) != 0 && o.ranges[0].start == 0
	var position uint64
	var emitted bool
	remaining := o.ranges
	write := func(data []byte) error {
		if emitted && len(o.outputDelim) > 0 {
			if _, err := out.Write(o.outputDelim); err != nil {
				return err
			}
		}
		emitted = true
		_, err := out.Write(data)
		return err
	}
	field := func(data []byte) error {
		selected := len(remaining) != 0 && position >= remaining[0].start
		position++
		if len(remaining) != 0 && position == remaining[0].end {
			remaining = remaining[1:]
		}
		if selected {
			return write(data)
		}
		return nil
	}
	finish := func() error {
		if err := out.WriteByte(o.terminator); err != nil {
			return err
		}
		return out.Flush()
	}
	err := textRecords(ctx, r, o.terminator, external, func(line []byte) error {
		terminated := line[len(line)-1] == o.terminator
		if terminated {
			line = line[:len(line)-1]
		}
		if !wholeFile {
			position, emitted, remaining = 0, false, o.ranges
		}
		switch {
		case !o.fields:
			for i, span := range remaining {
				if span.start >= uint64(len(line)) {
					break
				}
				if i%1024 == 0 && ctx.Err() != nil {
					return ctx.Err()
				}
				if err := write(line[span.start:min(span.end, uint64(len(line)))]); err != nil {
					return err
				}
			}
		case wholeFile && (terminated || position > 0):
			return field(line)
		case bytes.IndexByte(line, o.delim) < 0:
			if o.suppress {
				return nil
			}
			if _, err := out.Write(line); err != nil {
				return err
			}
		default:
			// GNU cut buffers the first field when it needs a delimiter
			// to decide whether to print it. In -z mode, if EOF follows
			// that first delimiter immediately, it omits the final NUL.
			omitNUL := !terminated && o.terminator == 0 && selectFirst == o.suppress &&
				bytes.IndexByte(line, o.delim) == len(line)-1
			for len(remaining) > 0 {
				if position%1024 == 0 && ctx.Err() != nil {
					return ctx.Err()
				}
				// An open-ended selection with the original delimiter
				// can copy the entire suffix, including empty fields.
				if span := remaining[0]; keepDelim && span.end == math.MaxUint64 && position >= span.start {
					if err := write(line); err != nil {
						return err
					}
					break
				}
				part, rest, more := bytes.Cut(line, []byte{o.delim})
				if err := field(part); err != nil {
					return err
				}
				if !more {
					break
				}
				line = rest
			}
			if omitNUL {
				return out.Flush()
			}
		}
		return finish()
	})
	if err == nil && wholeFile && position > 0 && (!o.suppress || emitted || position > 1) {
		return finish()
	}
	return err
}
