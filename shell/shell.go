// Package shell evaluates commands against a virtual workspace.
package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"strings"

	"github.com/Suhaibinator/AgentFS/vfs"
)

const defaultIntermediateBytes = 8 << 20

// Call is one invocation of a registered command.
type Call struct {
	FS       *vfs.FS
	Args     []string
	Stdin    io.Reader
	HasStdin bool
	Stdout   io.Writer
	Stderr   io.Writer
}

type Command func(context.Context, *Call) error

type Engine struct {
	Commands             map[string]Command
	MaxIntermediateBytes int
}

func New() *Engine {
	engine := &Engine{Commands: make(map[string]Command), MaxIntermediateBytes: defaultIntermediateBytes}
	for _, commands := range []map[string]Command{navigationCommands(), textCommands(), editCommands(), gitCommands()} {
		maps.Copy(engine.Commands, commands)
	}
	engine.Commands["help"] = engine.help
	return engine
}

type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

// Exit reports a command exit status without emitting a diagnostic.
func Exit(code int) error {
	if code == 0 {
		return nil
	}
	return exitError(code)
}

// Run parses the complete input before executing any commands. It returns a
// shell status, together with an error when execution cannot safely continue.
func (e *Engine) Run(ctx context.Context, fsys *vfs.FS, script string, stdout, stderr io.Writer) (int, error) {
	if err := ctx.Err(); err != nil {
		return 1, err
	}
	out, diagnostics := &checkedWriter{writer: stdout}, &checkedWriter{writer: stderr}
	pipelines, err := parse(script)
	if err != nil {
		_, _ = fmt.Fprintln(diagnostics, err)
		return 2, diagnostics.err
	}
	status := 0
	for _, p := range pipelines {
		if p.connector == "&&" && status != 0 || p.connector == "||" && status == 0 {
			continue
		}
		status, err = e.runPipeline(ctx, fsys, p, status, out, diagnostics)
		if err != nil {
			return status, err
		}
	}
	return status, nil
}

func (e *Engine) runPipeline(ctx context.Context, fsys *vfs.FS, p pipeline, status int, stdout, stderr *checkedWriter) (int, error) {
	limit := e.MaxIntermediateBytes
	if limit <= 0 {
		limit = defaultIntermediateBytes
	}
	isolated := len(p.commands) > 1
	previousStatus := status
	var input []byte
	var hasInput bool
	for i, command := range p.commands {
		if err := ctx.Err(); err != nil {
			return 1, err
		}
		out := stdout
		intermediate := &limitedBuffer{limit: limit}
		if i < len(p.commands)-1 {
			out = &checkedWriter{writer: intermediate}
		}
		call := &Call{FS: fsys, Stdin: bytes.NewReader(input), HasStdin: hasInput, Stdout: out, Stderr: stderr}
		code, err := e.runCommand(ctx, command, call, previousStatus, limit, isolated)
		status = code
		if err := errors.Join(err, out.err, stderr.err); err != nil {
			return status, err
		}
		input, hasInput = intermediate.Bytes(), true
	}
	return status, nil
}

func (e *Engine) runCommand(ctx context.Context, command simpleCommand, call *Call, status, limit int, isolated bool) (code int, runErr error) {
	fsys := call.FS
	cwd, env := fsys.State.Cwd, fsys.State.Env
	if isolated {
		defer func() { fsys.State.Cwd, fsys.State.Env = cwd, env }()
		fsys.State.Env = maps.Clone(env)
	}
	expansion := expansion{fs: fsys, status: status}
	assignments := make(map[string]string)
	commandWord := false
	for _, w := range command.words {
		if !commandWord {
			if name, value, ok := assignment(w); ok {
				expansion.assigned = assignments
				fields, err := expansion.fields(value, false)
				expansion.assigned = nil
				if err != nil {
					return report(call.Stderr, "", err)
				}
				assignments[name] = fields[0].value
				continue
			}
		}
		commandWord = true
		args, err := expansion.words(ctx, w)
		if err != nil {
			return report(call.Stderr, "", err)
		}
		call.Args = append(call.Args, args...)
	}

	var redirections []*redirectFile
	var redirectWriters []*checkedWriter
	files := make(map[string]*redirectFile)
	diagnostics := call.Stderr
	defer func() {
		if runErr == nil {
			for _, writer := range redirectWriters {
				if writer.err != nil {
					code, runErr = 1, writer.err
					return
				}
			}
			for _, file := range redirections {
				if file.dirty {
					if err := fsys.WriteFile(ctx, file.path, file.data); err != nil {
						code, runErr = report(diagnostics, "", err)
						return
					}
				}
			}
		}
	}()
	var inputPath string
	for _, redirect := range command.redirects {
		if isHereDocument(redirect.operator) {
			body, err := expansion.fields(redirect.body, false)
			if err != nil {
				return report(call.Stderr, "", err)
			}
			call.Stdin, call.HasStdin = strings.NewReader(body[0].value), true
			inputPath = ""
			continue
		}
		fields, err := expansion.fields(redirect.target, false)
		if err != nil {
			return report(call.Stderr, "", err)
		}
		target := fields[0].value
		if target == "" {
			return report(call.Stderr, "", fmt.Errorf("empty redirect path"))
		}
		if redirect.operator == "<" {
			contents, err := fsys.ReadFile(ctx, target)
			if err != nil {
				return report(call.Stderr, target, err)
			}
			call.Stdin, call.HasStdin = bytes.NewReader(contents), true
			inputPath = fsys.Abs(target)
			continue
		}
		appendOutput := strings.HasSuffix(redirect.operator, ">>")
		if err := openRedirect(ctx, fsys, target, appendOutput); err != nil {
			return report(call.Stderr, target, err)
		}
		filePath := fsys.Abs(target)
		file := files[filePath]
		if file == nil {
			file = &redirectFile{ctx: ctx, fs: fsys, path: filePath, limit: limit}
			files[filePath] = file
			redirections = append(redirections, file)
		}
		if !appendOutput && inputPath == filePath {
			call.Stdin = strings.NewReader("")
		}
		writer := &checkedWriter{writer: &redirectWriter{file: file, append: appendOutput}}
		redirectWriters = append(redirectWriters, writer)
		if strings.HasPrefix(redirect.operator, "2") {
			call.Stderr = writer
		} else {
			call.Stdout = writer
		}
	}
	if len(assignments) > 0 {
		if len(call.Args) > 0 && !isolated {
			defer func() { fsys.State.Env = env }()
			fsys.State.Env = maps.Clone(env)
		}
		if fsys.State.Env == nil {
			fsys.State.Env = make(map[string]string)
		}
		maps.Copy(fsys.State.Env, assignments)
	}
	code, runErr = e.invoke(ctx, call)
	if runErr != nil {
		return code, runErr
	}
	return code, ctx.Err()
}

func (e *Engine) invoke(ctx context.Context, call *Call) (int, error) {
	if len(call.Args) == 0 {
		return 0, nil
	}
	name := call.Args[0]
	call.Args = call.Args[1:]
	handler, ok := e.Commands[name]
	if !ok {
		_, err := fmt.Fprintf(call.Stderr, "%s: command not found (%s)\n", name, e.commandHint(name))
		return 127, err
	}
	err := handler(ctx, call)
	if err == nil {
		return 0, nil
	}
	if exit, ok := errors.AsType[exitError](err); ok {
		return int(exit), nil
	}
	if _, ok := errors.AsType[usageError](err); ok {
		if form := commandForms[name]; form != "" {
			err = fmt.Errorf("%w (supported form: %s)", err, form)
		}
	}
	return report(call.Stderr, name, err)
}

func report(stderr io.Writer, name string, err error) (int, error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrIntermediateLimit) {
		return 1, err
	}
	if name != "" {
		_, err = fmt.Fprintf(stderr, "%s: %v\n", name, err)
	} else {
		_, err = fmt.Fprintln(stderr, err)
	}
	return 1, err
}

type checkedWriter struct {
	writer io.Writer
	err    error
}

func (w *checkedWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	n, err := w.writer.Write(p)
	if err == nil && n < len(p) {
		err = io.ErrShortWrite
	}
	w.err = err
	return n, err
}

// ErrIntermediateLimit reports that a pipeline stage or redirection exceeded
// the engine's configured buffer limit.
var ErrIntermediateLimit = errors.New("shell intermediate output limit exceeded")

type limitedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.Len() {
		return 0, fmt.Errorf("%w (%d bytes)", ErrIntermediateLimit, b.limit)
	}
	return b.Buffer.Write(p)
}

type redirectFile struct {
	ctx   context.Context
	fs    *vfs.FS
	path  string
	limit int
	data  []byte
	dirty bool
}

type redirectWriter struct {
	file   *redirectFile
	append bool
	offset int
}

func (w *redirectWriter) Write(data []byte) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	file := w.file
	if w.append {
		if !file.dirty {
			previous, err := file.fs.ReadFile(file.ctx, file.path)
			if err != nil {
				return 0, err
			}
			file.data = previous
		}
		w.offset = len(file.data)
	}
	if len(data) > file.limit-w.offset {
		return 0, fmt.Errorf("%w (%d bytes)", ErrIntermediateLimit, file.limit)
	}
	end := w.offset + len(data)
	if end > len(file.data) {
		file.data = append(file.data, make([]byte, end-len(file.data))...)
	}
	copy(file.data[w.offset:end], data)
	w.offset = end
	file.dirty = true
	return len(data), nil
}

func openRedirect(ctx context.Context, fsys *vfs.FS, target string, appendOutput bool) error {
	create := true
	if appendOutput {
		entry, err := fsys.Stat(ctx, target)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err == nil && !entry.Mode.IsRegular() {
			return fmt.Errorf("not a regular file")
		}
		create = err != nil
	}
	if create {
		return fsys.WriteFile(ctx, target, nil)
	}
	return nil
}
