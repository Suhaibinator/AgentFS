package shell

import (
	"context"
	"fmt"
	"io"
	"io/fs"

	"github.com/Suhaibinator/AgentFS/vfs"
)

const teeBlockSize = 8192

// Open destinations before reading, as for a shell redirect. Stream stdout
// immediately and share one bounded copy among empty files. Writing
// each chunk back to the VFS would retain a blob for every growing prefix.
func teeCommand(ctx context.Context, c *Call) (result error) {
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
		r = &runner{fsys: c.FS, files: make(openFiles), limit: defaultIntermediateBytes}
	}

	status := 0
	fail := func(name string, err error) error {
		if isContextInterruption(err) || isLimitError(err) {
			return err
		}
		status = 1
		return reportTextOperand(c, "tee", c.fileDiagnostic("tee", name, err))
	}
	// A suspended tee keeps its own descriptors. If the reader moves or
	// unlinks an output, future blocks still go to the file we opened.
	out := teeOutput{
		ctx: ctx, input: &limitedBuffer{limit: r.limit},
		remaining: max(32<<20, r.limit), fail: fail,
	}
	defer func() {
		// A read error or a downstream pipe closing cannot undo blocks
		// already forwarded. Only an interrupted execution discards them.
		flush := !isLimitError(result) && !isContextInterruption(result)
		for _, target := range out.targets {
			if err := r.files.closeOutput(ctx, target.file, flush); err != nil {
				if err := fail(target.name, err); err != nil {
					result, flush = err, false
				}
			}
		}
		if result == nil {
			result = Exit(status)
		}
	}()
	seen := make(map[string]int)
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		path := c.FS.Abs(name)
		var openErr error
		if name == "" {
			openErr = fs.ErrNotExist
		} else {
			openErr = r.openRedirect(ctx, c, name, appendMode)
		}
		if openErr != nil {
			if err := fail(name, openErr); err != nil {
				return err
			}
			continue
		}
		if path == vfs.NullDevice {
			continue
		}
		if i, ok := seen[path]; ok {
			// Non-appending descriptors start at the same offset.
			if appendMode {
				out.targets[i].copies++
			}
			continue
		}
		seen[path] = len(out.targets)
		file := r.redirectFile(path)
		file.writers++
		out.targets = append(out.targets, teeTarget{
			redirectWriter: redirectWriter{file: file, append: appendMode},
			name:           name, copies: 1,
		})
	}

	dst := c.Stdout
	if len(out.targets) != 0 {
		dst = io.MultiWriter(dst, &out)
	}
	_, err = io.CopyBuffer(dst, teeInput{textContextReader{ctx, c.Stdin}}, make([]byte, teeBlockSize))
	return err
}

// Diagnose input failures separately from errors writing the same block.
type teeInput struct{ textContextReader }

func (r teeInput) Read(p []byte) (int, error) {
	n, err := r.textContextReader.Read(p)
	if err != nil && err != io.EOF && !isContextInterruption(err) && !isLimitError(err) && !isBrokenPipe(err) {
		reason, _ := linuxError(err)
		return n, fmt.Errorf("read error: %s", reason)
	}
	return n, err
}

type teeTarget struct {
	redirectWriter
	name            string
	copies, charged int
	failed          bool
}

type teeOutput struct {
	ctx       context.Context
	input     *limitedBuffer
	written   int
	targets   []teeTarget
	remaining int
	fail      func(string, error) error
}

func (out *teeOutput) Write(block []byte) (int, error) {
	// Count the entire stream even if every target is private or failed.
	if len(block) > out.input.limit-out.written {
		return 0, fmt.Errorf("%w (%d bytes)", ErrIntermediateLimit, out.input.limit)
	}
	out.written += len(block)
	for i := range out.targets {
		t := &out.targets[i]
		if t.failed {
			continue
		}
		if err := t.writeBlock(out, block); err != nil {
			t.failed = true
			if err := out.fail(t.name, err); err != nil {
				return 0, err
			}
		}
	}
	return len(block), nil
}

func (t *teeTarget) writeBlock(out *teeOutput, block []byte) error {
	if err := t.prepare(out.ctx); err != nil {
		return err
	}
	f := t.file
	// Empty outputs can share the input until another writer changes
	// one of them. Keep each descriptor's offset even after truncation.
	if f.shared == out.input || out.written == len(block) && t.copies == 1 && len(f.data) == 0 {
		if err := f.markWrite(out.ctx); err != nil {
			return err
		}
		// Only the first target still sharing this block needs to copy it.
		if out.input.Len() < out.written {
			if _, err := out.input.Write(block); err != nil {
				return err
			}
		}
		f.data, f.shared, f.dirty = out.input.Bytes(), out.input, true
		t.offset = len(f.data)
		f.refreshInputs()
		return nil
	}
	// Existing contents and repeated appends need separate buffers.
	// Bound their combined size as well as each individual file.
	size := max(len(f.data), t.offset+len(block)*t.copies)
	if size > f.limit {
		return fmt.Errorf("%w (%d bytes)", ErrIntermediateLimit, f.limit)
	}
	if size > out.remaining+t.charged {
		return fmt.Errorf("%w: combined tee append size", ErrIntermediateLimit)
	}
	out.remaining += t.charged - size
	t.charged = size
	for range t.copies {
		if _, err := t.write(out.ctx, block); err != nil {
			return err
		}
	}
	return nil
}
