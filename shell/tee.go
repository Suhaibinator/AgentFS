package shell

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
	"syscall"

	"github.com/Suhaibinator/AgentFS/vfs"
)

const teeBlockSize = 8192

// Open destinations before reading, as for a shell redirect. Stream stdout
// immediately, but keep just one bounded copy for all the files. Writing
// each chunk back to the VFS would retain a blob for every growing prefix.
func teeCommand(ctx context.Context, c *Call) error {
	appendMode := false
	names, err := parseTextOptions(c.Args, map[string]string{"--append": "-a"}, nil, func(option, _ string) error {
		if option != "-a" {
			return usageErrorf("unsupported option %q", option)
		}
		appendMode = true
		return nil
	})
	if err != nil {
		return err
	}
	r := c.shell
	if r == nil {
		r = &runner{limit: defaultIntermediateBytes}
	}

	writers := []io.Writer{c.Stdout}
	stdout, stderr := teeRedirect(c.Stdout), teeRedirect(c.Stderr)
	status := 0
	fail := func(name string, err error) error {
		if isContextInterruption(err) || isLimitError(err) {
			return err
		}
		status = 1
		return reportTextOperand(c, "tee", fileDiagnostic("tee", name, err))
	}
	type target struct {
		name, path string
		copies     int
	}
	var targets []target
	seen := make(map[string]int)
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		path := c.FS.Abs(name)
		var openErr error
		switch {
		case name == "":
			name, openErr = "''", fs.ErrNotExist
		case strings.HasSuffix(name, "/"):
			openErr = syscall.EISDIR
		case path == vfs.NullDevice:
			_, openErr = c.FS.Stat(ctx, name)
			if openErr == nil {
				continue
			}
		default:
			openErr = r.openRedirect(ctx, c.FS, name, appendMode)
		}
		if openErr != nil {
			if err := fail(name, openErr); err != nil {
				return err
			}
			continue
		}
		// If the command also redirects to this file, share its buffer.
		// Independent writes would lose one append when the redirect closes.
		var shared *redirectFile
		if stdout != nil && stdout.path == path {
			shared = stdout
		} else if stderr != nil && stderr.path == path {
			shared = stderr
		}
		if shared != nil {
			if !appendMode {
				shared.data, shared.dirty = nil, true
			}
			writers = append(writers, &redirectWriter{file: shared, append: appendMode})
			continue
		}
		if i, ok := seen[path]; ok {
			// Non-appending descriptors start at the same offset.
			if appendMode {
				targets[i].copies++
			}
			continue
		}
		seen[path] = len(targets)
		targets = append(targets, target{name, path, 1})
	}

	input := &limitedBuffer{limit: r.limit}
	if len(targets) != 0 {
		writers = append(writers, input)
	}
	_, copyErr := io.CopyBuffer(io.MultiWriter(writers...), textContextReader{ctx, c.Stdin}, make([]byte, teeBlockSize))
	if isLimitError(copyErr) || isContextInterruption(copyErr) {
		return copyErr
	}
	// A downstream reader may have stopped early. Keep the blocks tee
	// already forwarded, then propagate the broken pipe without diagnosing it.
	if input.Len() > 0 {
		// Appending to many distinct prefixes creates a separate blob for
		// each destination. Bound the combined work as well as each file.
		remaining := max(32<<20, r.limit)
		for _, file := range targets {
			data := input.Bytes()
			if appendMode {
				previous, err := c.FS.ReadFile(ctx, file.path)
				if err != nil {
					if err := fail(file.name, err); err != nil {
						return err
					}
					continue
				}
				data, err = teeAppend(previous, data, file.copies, r.limit, &remaining)
				if err != nil {
					return err
				}
			}
			if err := c.FS.WriteFile(ctx, file.path, data); err != nil {
				if err := fail(file.name, err); err != nil {
					return err
				}
				continue
			}
			r.refreshInputs(file.path, data)
		}
	}
	if copyErr != nil {
		return copyErr
	}
	return Exit(status)
}

func teeAppend(previous, data []byte, copies, limit int, remaining *int) ([]byte, error) {
	// Empty destinations can all share the original input blob.
	if len(previous) == 0 && copies == 1 {
		return data, nil
	}
	if len(data) > (limit-len(previous))/copies {
		return nil, fmt.Errorf("%w (%d bytes)", ErrIntermediateLimit, limit)
	}
	size := len(previous) + len(data)*copies
	if size > *remaining {
		return nil, fmt.Errorf("%w: combined tee append size", ErrIntermediateLimit)
	}
	*remaining -= size
	// Repeated names append each input block once per operand.
	joined := slices.Grow(previous, len(data)*copies)
	for block := range slices.Chunk(data, teeBlockSize) {
		for range copies {
			joined = append(joined, block...)
		}
	}
	return joined, nil
}

// A pipeline's last stage inherits the enclosing shell's redirects.
func teeRedirect(w io.Writer) *redirectFile {
	for {
		switch out := w.(type) {
		case *checkedWriter:
			w = out.writer
		case stageOutput:
			w = out.writer
		case *redirectWriter:
			return out.file
		default:
			return nil
		}
	}
}
