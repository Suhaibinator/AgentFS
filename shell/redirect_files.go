package shell

import (
	"bufio"
	"bytes"
	"context"
	"io"

	"github.com/Suhaibinator/AgentFS/vfs"
)

// All named descriptors for a file share its contents. Unlinking the
// name leaves existing descriptors open but frees it for a new file.
type openFiles map[string]*redirectFile

// Keep a utility's partially filled output block private to that invocation.
// Publishing every line immediately lets it consume its own output, while
// delaying until the redirect closes hides completed writes inside groups.
// Separate pipes and host streams keep their usual streaming behavior.
type bufferedUtilityOutput struct {
	*bufio.Writer
	dst   io.Writer
	lines *ripgrepLines
}

// Ripgrep's block writer wraps Rust's line-buffered stdout. A filename
// prefix flushed on its own is still private until the line arrives.
type ripgrepLines struct{ *bufio.Writer }

func (w *ripgrepLines) Write(p []byte) (int, error) {
	end := bytes.LastIndexByte(p, '\n') + 1
	if end == 0 {
		return w.Writer.Write(p)
	}
	if n, err := w.Writer.Write(p[:end]); err != nil {
		return n, err
	}
	if err := w.Flush(); err != nil {
		return end, err
	}
	n, err := w.Writer.Write(p[end:])
	return end + n, err
}

// Rust's BufWriter flushes the pending bytes before a write that
// won't fit. Writes at least as large as its buffer bypass it entirely.
func (out *bufferedUtilityOutput) writeRipgrep(value string) error {
	if out.lines == nil {
		out.lines = &ripgrepLines{bufio.NewWriterSize(out.dst, 1024)}
		out.Writer.Reset(out.lines)
	}
	if len(value) > out.Available() {
		if err := out.Writer.Flush(); err != nil {
			return err
		}
	}
	if len(value) >= out.Size() {
		_, err := out.lines.Write([]byte(value))
		return err
	}
	return writeText(out.Writer, value)
}

func (out *bufferedUtilityOutput) Flush() error {
	if err := out.Writer.Flush(); err != nil || out.lines == nil {
		return err
	}
	return out.lines.Flush()
}

// A pipeline stage wraps its inherited descriptors separately even when
// the surrounding group duplicated one onto the other with 2>&1.
func inheritedOutput(w io.Writer) *checkedWriter {
	out, _ := w.(*checkedWriter)
	for out != nil {
		stage, ok := out.writer.(stageOutput)
		if !ok {
			break
		}
		out, _ = stage.writer.(*checkedWriter)
	}
	return out
}

func bufferUtilityOutput(name string, command Command) Command {
	size := linuxFileBlock
	if name == "rg" {
		size = 8 << 10
	}
	return func(ctx context.Context, call *Call) error {
		dst := call.Stdout
		if outputRedirect(dst) == nil {
			// sed and rg report errors without flushing stdout. This is
			// observable on a pipe or in a substitution with merged output.
			if name != "sed" && name != "rg" {
				return command(ctx, call)
			}
			if out := inheritedOutput(dst); out == nil || out != inheritedOutput(call.Stderr) {
				return command(ctx, call)
			}
		}
		out := &bufferedUtilityOutput{Writer: bufio.NewWriterSize(dst, size), dst: dst}
		call.Stdout = out
		err := command(ctx, call)
		call.Stdout = dst
		if !isLimitError(err) && !isContextInterruption(err) {
			if writeErr := out.Flush(); writeErr != nil {
				return writeErr
			}
		}
		return err
	}
}

// The final stage of a pipeline can inherit a redirect outside the pipe.
func outputRedirect(w io.Writer) *redirectWriter {
	for {
		switch out := w.(type) {
		case *checkedWriter:
			w = out.writer
		case stageOutput:
			w = out.writer
		case *bufferedUtilityOutput:
			w = out.dst
		case *redirectWriter:
			return out
		default:
			return nil
		}
	}
}

func (r *runner) redirectFile(path string) *redirectFile {
	file := r.files[path]
	if file == nil {
		file = &redirectFile{path: path, fs: r.fsys, budget: r.budget, limit: r.limit}
		r.files[path] = file
	}
	return file
}

func (files openFiles) read(path string) ([]byte, bool) {
	if file := files[path]; file != nil && file.dirty {
		return file.data, true
	}
	return nil, false
}

// Record actual writes in modification order. Consecutive chunks with
// no intervening filesystem change can share their logical timestamp.
func (f *redirectFile) markWrite(ctx context.Context) error {
	if f.path == "" || f.dirty && f.fs.State.Modified[f.path] == f.fs.State.ModificationClock {
		return nil
	}
	return f.fs.Touch(ctx, f.path, false)
}

func (f *redirectFile) flush(ctx context.Context) error {
	if err := f.fs.FlushBufferedWrite(ctx, f.path, f.data); err != nil {
		return err
	}
	f.dirty, f.shared = false, nil
	return nil
}

func (files openFiles) closeOutput(ctx context.Context, file *redirectFile, flush bool) error {
	file.writers--
	files.release(file)
	if flush && file.writers == 0 && file.dirty && file.path != "" {
		return file.flush(ctx)
	}
	return nil
}

func (files openFiles) release(file *redirectFile) {
	if file.writers == 0 && len(file.inputs) == 0 {
		delete(files, file.path)
	}
}

func (files openFiles) unlink(path string) {
	if file := files[path]; file != nil {
		file.path = ""
		delete(files, path)
	}
}

func (f *redirectFile) openInput(contents []byte) *fileInput {
	if f.inputs == nil {
		f.inputs = make(map[*fileInput]bool)
	}
	if !f.dirty {
		f.data = contents
	}
	input := &fileInput{Reader: bytes.NewReader(contents), file: f}
	f.inputs[input] = true
	return input
}

func (files openFiles) closeInput(input *fileInput) {
	delete(input.file.inputs, input)
	files.release(input.file)
}

// An in-place overwrite keeps each descriptor's position even if
// truncation leaves it beyond the new end of the file.
func (f *redirectFile) refreshInputs() {
	for input := range f.inputs {
		offset, _ := input.Seek(0, io.SeekCurrent)
		input.Reset(f.data)
		_, _ = input.Seek(offset, io.SeekStart)
	}
}

func (files openFiles) replace(path string, data []byte) {
	if file := files[path]; file != nil {
		file.data, file.dirty, file.shared = bytes.Clone(data), false, nil
		file.refreshInputs()
	}
}

// Stage changes until the whole edit succeeds. An open descriptor retains
// the most recent in-place write even if a later patch step unlinks it.
type fileTransfer struct {
	target string // empty once detached from the directory entry
	ref    string // last overwrite, independent of the final target name
}

func (c *Call) overwriteFile(ctx context.Context, name string, data []byte) error {
	if err := c.FS.WriteFile(ctx, name, data); err != nil {
		return err
	}
	if c.fileTransfers == nil {
		return nil
	}
	path := c.FS.Abs(name)
	file := c.shell.files[path]
	if change, ok := c.fileTransfers[file]; file == nil || ok && change.target != path {
		return nil
	}
	c.fileTransfers[file] = fileTransfer{target: path, ref: c.FS.State.Overlay[path].Ref}
	return nil
}

// A move displaces any previous target. Moving across filesystems copies
// and unlinks the source, leaving its descriptors detached.
func (c *Call) transferFiles(source, target string) {
	if c.fileTransfers == nil {
		return
	}
	for name, file := range c.shell.files {
		change, ok := c.fileTransfers[file]
		if ok {
			name = change.target
		}
		switch name {
		case source:
			change.target = target
			if target != "" && !c.sameMount(source, target) {
				change.target = ""
			}
		case target:
			change.target = ""
		default:
			continue
		}
		c.fileTransfers[file] = change
	}
}

func (c *Call) commitFileTransfers(before, after *vfs.State) {
	files := c.shell.files
	for name, file := range files {
		change, transferred := c.fileTransfers[file]
		if !transferred && before.Overlay[name] == after.Overlay[name] && before.Modified[name] == after.Modified[name] {
			continue
		}
		if change.ref != "" {
			files.replace(name, after.Blobs[change.ref])
		}
		if name == change.target {
			continue
		}
		// Other atomic edits (including rm and sed -i) remove or replace
		// the directory entry. Retain open bytes, detached from the name.
		delete(files, name)
		file.path = change.target
	}
	// Install new names only after removing all displaced destinations.
	for file, change := range c.fileTransfers {
		if change.target != "" {
			files[change.target] = file
		}
	}
}
