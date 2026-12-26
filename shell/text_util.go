package shell

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
)

// parseTextOptions accepts options between operands until "--". The caller
// lists the options requiring a value, after mapping long names to their
// short forms, and rejects unknown options in apply. A separate alias ending
// in '=' can distinguish --unified=N from --unified, for example.
func parseTextOptions(args []string, long map[string]string, valueOptions []string, apply func(option, value string) error) ([]string, error) {
	var paths []string
	set := func(name, value string, attached bool) error {
		if slices.Contains(valueOptions, name) {
			if !attached {
				if len(args) == 0 {
					return usageErrorf("%s requires a value", name)
				}
				value, args = args[0], args[1:]
			}
		} else if attached {
			return usageErrorf("%s does not accept a value", name)
		}
		return apply(name, value)
	}
	for len(args) != 0 {
		arg := args[0]
		args = args[1:]
		switch {
		case arg == "--":
			return append(paths, args...), nil
		case len(arg) < 2 || arg[0] != '-':
			paths = append(paths, arg)
		case strings.HasPrefix(arg, "--"):
			name, value, attached := strings.Cut(arg, "=")
			if attached && long[name+"="] != "" {
				name = long[name+"="]
			} else if short := long[name]; short != "" {
				name = short
			}
			if err := set(name, value, attached); err != nil {
				return nil, err
			}
		default:
			for i := 1; i < len(arg); i++ {
				name := "-" + arg[i:i+1]
				if slices.Contains(valueOptions, name) {
					if err := set(name, arg[i+1:], i+1 < len(arg)); err != nil {
						return nil, err
					}
					break
				}
				if err := apply(name, ""); err != nil {
					return nil, err
				}
			}
		}
	}
	return paths, nil
}

// textRecords passes records, including any terminator, to visit. Ordinary
// lines borrow the reader's buffer. Longer records reuse one scratch slice.
// Only the host's standard input can supply an unbounded record. Virtual
// files have finite contents, and the shell already limits pipes.
func textRecords(ctx context.Context, r io.Reader, sep byte, external bool, visit func([]byte) error) error {
	// Virtual file contents are already in memory. Borrow each record
	// directly, avoiding a second growing copy of very long lines.
	if file, ok := r.(*bytes.Buffer); ok && !external {
		for file.Len() > 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			end := bytes.IndexByte(file.Bytes(), sep) + 1
			if end == 0 {
				end = file.Len()
			}
			if err := visit(file.Next(end)); err != nil {
				return err
			}
		}
		return nil
	}
	in := bufio.NewReader(r)
	var scratch []byte
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		record, err := in.ReadSlice(sep)
		if err == bufio.ErrBufferFull || len(scratch) != 0 {
			if external && len(scratch) > defaultIntermediateBytes-len(record) {
				return fmt.Errorf("standard input record exceeds %d bytes", defaultIntermediateBytes)
			}
			scratch = append(scratch, record...)
			if err == bufio.ErrBufferFull {
				continue
			}
			record, scratch = scratch, scratch[:0]
		}
		if len(record) != 0 {
			if err := visit(record); err != nil {
				return err
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
