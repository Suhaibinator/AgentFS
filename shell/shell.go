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

func (e *Engine) runCommand(ctx context.Context, command simpleCommand, call *Call, status, limit int, isolated bool) (int, error) {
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

	redirections := make([]outputRedirect, 0, len(command.redirects))
	for _, redirect := range command.redirects {
		if redirect.operator == "<<" {
			body, err := expansion.hereDocument(redirect)
			if err != nil {
				return report(call.Stderr, "", err)
			}
			call.Stdin, call.HasStdin = strings.NewReader(body), true
			continue
		}
		paths, err := expansion.words(ctx, redirect.target)
		if err != nil {
			return report(call.Stderr, "", err)
		}
		if len(paths) != 1 {
			return report(call.Stderr, "", fmt.Errorf("ambiguous redirect"))
		}
		if paths[0] == "" {
			return report(call.Stderr, "", fmt.Errorf("empty redirect path"))
		}
		target := fsys.Abs(paths[0])
		if redirect.operator == "<" {
			contents, err := fsys.ReadFile(ctx, target)
			if err != nil {
				return report(call.Stderr, target, err)
			}
			call.Stdin, call.HasStdin = bytes.NewReader(contents), true
			continue
		}
		out, err := openRedirect(ctx, fsys, target, strings.HasSuffix(redirect.operator, ">>"), limit)
		if err != nil {
			return report(call.Stderr, target, err)
		}
		redirections = append(redirections, out)
		if strings.HasPrefix(redirect.operator, "2") {
			call.Stderr = out.writer
		} else {
			call.Stdout = out.writer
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
	code, err := e.invoke(ctx, call)
	if err != nil {
		return code, err
	}
	for _, output := range redirections {
		if output.writer.err != nil {
			return 1, output.writer.err
		}
		if output.contents.Len() > 0 {
			data := output.contents.Bytes()
			if output.append {
				previous, err := fsys.ReadFile(ctx, output.path)
				if err != nil {
					return report(call.Stderr, output.path, err)
				}
				if len(previous) > limit-len(data) {
					return 1, fmt.Errorf("%w (%d bytes)", ErrIntermediateLimit, limit)
				}
				data = append(previous, data...)
			}
			if err := fsys.WriteFile(ctx, output.path, data); err != nil {
				return report(call.Stderr, output.path, err)
			}
		}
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
		_, err := fmt.Fprintf(call.Stderr, "%s: command not found\n", name)
		return 127, err
	}
	err := handler(ctx, call)
	if err == nil {
		return 0, nil
	}
	var exit exitError
	if errors.As(err, &exit) {
		return int(exit), nil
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

type outputRedirect struct {
	path     string
	append   bool
	contents *limitedBuffer
	writer   *checkedWriter
}

func openRedirect(ctx context.Context, fsys *vfs.FS, target string, appendOutput bool, limit int) (outputRedirect, error) {
	create := true
	if appendOutput {
		entry, err := fsys.Stat(ctx, target)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return outputRedirect{}, err
		}
		if err == nil && !entry.Mode.IsRegular() {
			return outputRedirect{}, fmt.Errorf("not a regular file")
		}
		create = err != nil
	}
	buffer := &limitedBuffer{limit: limit}
	if create {
		if err := fsys.WriteFile(ctx, target, nil); err != nil {
			return outputRedirect{}, err
		}
	}
	return outputRedirect{target, appendOutput, buffer, &checkedWriter{writer: buffer}}, nil
}
