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
	"path"
	"strings"
	"syscall"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

const (
	defaultIntermediateBytes = 8 << 20
	defaultMaxSteps          = 100_000
	defaultMaxDuration       = 30 * time.Second
	maxEvaluatorDepth        = 64
)

// Call is one invocation of a registered command.
type Call struct {
	line     uint
	FS       *vfs.FS
	Args     []string
	Stdin    io.Reader
	HasStdin bool
	Stdout   io.Writer
	Stderr   io.Writer

	shell                *runner // the invoking script, for shell builtins
	status               int     // $? when the command started
	compoundStatus       bool    // a body evaluated errexit for its own commands
	ignoreErrexit        bool    // the command runs where errexit is ignored
	temporaryAssignments map[string]savedVariable
	fileTransfers        map[*redirectFile]fileTransfer // staged by atomicEdit
}

// Command implementations must honor context cancellation.
//
// In a pipeline, Stdin and Stdout are pipes to the neighbouring stages, and
// the stages take turns: a read or write hands control to another stage when
// the pipe is empty or full. A command must therefore use Stdin, Stdout and
// Stderr on the goroutine it was called on, and may not hold a lock that
// another command needs while it reads or writes them. A write fails with
// ErrBrokenPipe once the next stage has finished. See Call.Flush for
// commands that fetch their output in pages.
type Command func(context.Context, *Call) error

type Engine struct {
	Commands map[string]Command
	// Forms optionally describes host-registered commands for help NAME and
	// usage diagnostics, for example Forms["gh"] = "gh <command> ...".
	Forms map[string]string
	// MaxIntermediateBytes bounds the output that one pipeline stage passes
	// to the next, the output of a command substitution, and the size of
	// a redirected file. A nonpositive value uses the default.
	MaxIntermediateBytes int
	// MaxSteps and MaxDuration bound the entire script, including nested execution.
	// Nonpositive values use the defaults.
	MaxSteps    int
	MaxDuration time.Duration
	// Stdin optionally supplies the script's standard input, which is
	// otherwise empty. A command reads it when no pipe, here-document or <
	// redirect gives the command input of its own; its Call.HasStdin is
	// false. The engine calls Stdin when such a command first reads, with
	// the command's name and standard error, and the command reads the
	// result. A nil result is empty input.
	Stdin func(command string, stderr io.Writer) io.Reader
}

func New() *Engine {
	engine := &Engine{Commands: make(map[string]Command), MaxIntermediateBytes: defaultIntermediateBytes}
	for _, commands := range []map[string]Command{navigationCommands(), textCommands(), editCommands(), gitCommands(), builtinCommands()} {
		maps.Copy(engine.Commands, commands)
	}
	// These utilities read inputs as they produce output. A regular file
	// uses a 4 KiB stdio buffer on the Linux reference, or 8 KiB for rg.
	for _, name := range []string{"head", "tail", "cut", "nl", "uniq", "sed", "grep", "find"} {
		engine.Commands[name] = bufferFileOutput(engine.Commands[name], 4<<10)
	}
	engine.Commands["rg"] = bufferFileOutput(engine.Commands["rg"], 8<<10)
	engine.Commands["help"] = engine.help
	engine.Commands["timeout"] = timeoutCommand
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

// exitRequest stops the current shell: the script, or the pipeline element
// that runs as a subshell. It comes from exit, errexit, or a fatal error in a
// special builtin or expansion. builtin marks a request from exit itself.
type exitRequest struct {
	status  int
	builtin bool
}

func (e exitRequest) Error() string { return fmt.Sprintf("shell exit %d", e.status) }

// savedWorkingDir pairs an inactive shell's physical directory with the
// shell and environment that will resume there.
type savedWorkingDir struct {
	shell *runner
	env   map[string]string
}

// runner holds the state of one script execution. Options set by the script
// last until it ends, like a noninteractive sh -c.
type runner struct {
	engine      *Engine
	fsys        *vfs.FS
	limit       int
	budget      *stepBudget
	parsed      map[string]*functionDefinition
	positionals []string
	locals      map[string]savedVariable
	localPWD    bool   // a function has shadowed the implicit working directory
	logicalCwd  string // cached by pwd after a directory move, empty when current
	depth       int
	loopDepth   int
	sourceDepth int // files being run by . or source
	inFunction  bool
	errexit     bool
	nounset     bool
	pipefail    bool

	// The active temporary bindings supplied by function callers.
	functionAssignments map[string]savedVariable

	// Subshells share open files, including descriptors hidden by a
	// nested redirection. Each independently opened descriptor has its
	// own offset.
	files openFiles

	// Substitutions and pipelines share filesystem edits. A change to a
	// working directory must also account for shells waiting to resume.
	// The active shell uses fsys.State.Cwd and is absent from this map.
	savedCwds map[*string]savedWorkingDir
}

type streams struct {
	stdin    io.Reader
	hasStdin bool
	stdout   *checkedWriter
	stderr   *checkedWriter
}

// Run parses the complete input before executing any commands. It returns a
// shell status, together with an error when execution cannot safely continue.
func (e *Engine) Run(ctx context.Context, fsys *vfs.FS, script string, stdout, stderr io.Writer) (int, error) {
	status, _, err := e.RunNext(ctx, fsys, script, 0, stdout, stderr)
	return status, err
}

// RunNext is Run for a session that runs scripts one after another, as an
// interactive shell runs each line. $? starts at status, the previous
// script's result. exited reports whether the script ran the exit builtin,
// which ends such a session. Shell options such as set -e last only until
// the script ends.
func (e *Engine) RunNext(ctx context.Context, fsys *vfs.FS, script string, status int, stdout, stderr io.Writer) (_ int, exited bool, _ error) {
	if err := ctx.Err(); err != nil {
		return 1, false, err
	}
	duration := e.MaxDuration
	if duration <= 0 {
		duration = defaultMaxDuration
	}
	timeout := fmt.Errorf("%w: deadline exceeded (%s)", ErrExecutionLimit, duration)
	runCtx, cancel := context.WithTimeoutCause(ctx, duration, timeout)
	defer cancel()
	// A provider rate limit that cannot be waited out within the deadline
	// stops the whole script, as cancellation does, and RunNext returns the
	// *scm.RateLimitError so the host can run the invocation again after
	// it resets instead of the agent seeing partial output.
	runCtx, abort := context.WithCancelCause(runCtx)
	defer abort(nil)
	runCtx = scm.WithRateLimitHandler(runCtx, func(err *scm.RateLimitError) { abort(err) })
	budget := &stepBudget{ctx: runCtx, limit: e.MaxSteps}
	if budget.limit <= 0 {
		budget.limit = defaultMaxSteps
	}
	out := &checkedWriter{writer: stdout, budget: budget}
	diagnostics := &checkedWriter{writer: stderr, budget: budget}
	pipelines, err := parse(script)
	if ctxErr := executionContextError(ctx, runCtx); ctxErr != nil {
		return 1, false, ctxErr
	}
	if err != nil {
		_, _ = fmt.Fprintln(diagnostics, err)
		return 2, false, diagnostics.err
	}
	limit := e.MaxIntermediateBytes
	if limit <= 0 {
		limit = defaultIntermediateBytes
	}
	files := make(openFiles)
	r := &runner{
		engine: e, fsys: fsys.WithBufferedWrites(files.read), limit: limit, budget: budget,
		parsed: make(map[string]*functionDefinition), files: files, savedCwds: make(map[*string]savedWorkingDir),
	}
	status, err = r.list(runCtx, pipelines, streams{stdin: &scriptInput{engine: e}, stdout: out, stderr: diagnostics}, status, false)
	if ctxErr := executionContextError(ctx, runCtx); ctxErr != nil {
		return 1, false, ctxErr
	}
	if isLimitError(err) {
		return 1, false, err
	}
	if isBrokenPipe(err) {
		// Only a pipeline stage writes to a pipe, and it ends there.
		return brokenPipeStatus, false, errors.Join(out.err, diagnostics.err)
	}
	if exit, ok := errors.AsType[exitRequest](err); ok {
		return exit.status, exit.builtin, errors.Join(out.err, diagnostics.err)
	}
	return status, false, err
}

// list runs and-or lists in sequence. Errexit applies to the last pipeline of
// each and-or list unless the whole list runs where errexit is ignored.
func (r *runner) list(ctx context.Context, pipelines []pipeline, io streams, status int, ignoreErrexit bool) (int, error) {
	var err error
	for index, p := range pipelines {
		if p.connector == "&&" && status != 0 || p.connector == "||" && status == 0 {
			continue
		}
		last := index == len(pipelines)-1 || pipelines[index+1].connector != "&&" && pipelines[index+1].connector != "||"
		status, err = r.pipeline(ctx, p, io, status, ignoreErrexit || !last)
		if err != nil {
			return status, err
		}
	}
	return status, nil
}

func (r *runner) pipeline(ctx context.Context, p pipeline, io streams, status int, ignoreErrexit bool) (int, error) {
	if len(p.commands) > 1 {
		// Each stage is a subshell, and the stages stream. See pipe.go.
		codes, err := r.stream(ctx, p.commands, io, status, ignoreErrexit)
		status = codes[len(codes)-1]
		if err != nil {
			return status, err
		}
		if r.pipefail {
			for i := len(codes) - 1; status == 0 && i >= 0; i-- {
				status = codes[i]
			}
		}
		if status != 0 && r.errexit && !ignoreErrexit {
			return status, exitRequest{status: status}
		}
		return status, nil
	}
	if err := r.budget.take(ctx); err != nil {
		return 1, err
	}
	call := &Call{FS: r.fsys, Stdin: io.stdin, HasStdin: io.hasStdin, Stdout: io.stdout, Stderr: io.stderr, shell: r, status: status}
	if call.Stdin == nil {
		call.Stdin = bytes.NewReader(nil)
	}
	status, err := r.command(ctx, p.commands[0], call, ignoreErrexit)
	if err := errors.Join(err, writeFailure(io.stdout), writeFailure(io.stderr)); err != nil {
		return status, err
	}
	if status != 0 && r.errexit && !ignoreErrexit && !call.compoundStatus {
		return status, exitRequest{status: status}
	}
	return status, nil
}

func (r *runner) command(ctx context.Context, command simpleCommand, call *Call, ignoreErrexit bool) (code int, runErr error) {
	call.line = command.line
	fsys := call.FS
	if definition := command.function; definition != nil {
		r.define(definition)
		return 0, nil
	}
	call.ignoreErrexit = ignoreErrexit
	expansion := r.expansion(call)
	// Bash expands command words before evaluating prefix assignments.
	// Argument expansions such as ${x:=value} can affect those assignments.
	type binding struct {
		name  string
		value word
	}
	var prefix []binding
	commandWord := false
	for index, w := range command.words {
		if command.declarations[index] {
			// Both export and local expand each assignment operand to
			// one field without pathname expansion.
			fields, err := expansion.expandFields(ctx, w, declarationField)
			if err != nil {
				return expansionFailure(call, err)
			}
			call.Args = append(call.Args, fields[0].value)
			continue
		}
		if !commandWord {
			if name, value, ok := assignment(w); ok {
				prefix = append(prefix, binding{name, value})
				continue
			}
		}
		commandWord = true
		args, err := expansion.words(ctx, w)
		if err != nil {
			return expansionFailure(call, err)
		}
		call.Args = append(call.Args, args...)
	}

	var assignments map[string]string
	if len(prefix) != 0 {
		if fsys.State.Env == nil {
			fsys.State.Env = make(map[string]string)
		}
		// With no command, assignments are visible to redirections and
		// remain in effect even if opening a file fails. Otherwise only
		// later assignments see them until the command is invoked.
		target := fsys.State.Env
		if len(call.Args) != 0 {
			assignments = make(map[string]string, len(prefix))
			target = assignments
			expansion.assigned = assignments
		}
		for _, b := range prefix {
			fields, err := expansion.fields(ctx, b.value, false)
			if err != nil {
				return expansionFailure(call, err)
			}
			target[b.name] = fields[0].value
		}
		expansion.assigned = nil
	}

	var redirections []*redirectFile
	var redirectWriters []*checkedWriter
	var openedInput *fileInput
	diagnostics := call.Stderr
	defer func() {
		if openedInput != nil {
			r.files.closeInput(openedInput)
		}
		if runErr == nil || isShellFlow(runErr) {
			for _, writer := range redirectWriters {
				if writer.err != nil {
					code, runErr = 1, writer.err
					break
				}
			}
		}
		for _, file := range redirections {
			if err := r.files.closeOutput(ctx, file, runErr == nil || isShellFlow(runErr)); err != nil {
				code, runErr = report(diagnostics, "", err)
			}
		}
	}()
	// In redirect targets, for lists and case words, substitutions honor
	// their own set -e even if the enclosing command tests their status.
	call.ignoreErrexit = false
	for _, redirect := range command.redirects {
		if openedInput != nil && (redirect.operator == "<" || isHereDocument(redirect.operator)) {
			r.files.closeInput(openedInput)
			openedInput = nil
		}
		if isHereDocument(redirect.operator) {
			body, err := expansion.fields(ctx, redirect.body, false)
			if err != nil {
				return expansionFailure(call, err)
			}
			call.Stdin, call.HasStdin = hereDocumentInput(body[0].value), true
			continue
		}
		if redirect.operator == ">&" {
			source := call.Stdout
			if redirect.target[0].value == "2" {
				source = call.Stderr
			}
			if redirect.fd == 2 {
				call.Stderr = source
			} else {
				call.Stdout = source
			}
			continue
		}
		// Bash expands a redirect like a command word, including splitting
		// and pathname expansion. It must name exactly one destination.
		targets, err := expansion.words(ctx, redirect.target)
		if err != nil {
			return expansionFailure(call, err)
		}
		if len(targets) != 1 {
			return report(call.Stderr, "", fmt.Errorf("%s: %s: ambiguous redirect", call.bashLocation(), redirect.spelling))
		}
		target := targets[0]
		if target == "" {
			return redirectError(call, target, fs.ErrNotExist)
		}
		if redirect.operator == "<" {
			resolved, entry, err := resolveTextPath(ctx, fsys, target)
			if err != nil {
				return redirectError(call, target, err)
			}
			if entry.Mode.IsDir() {
				call.Stdin, call.HasStdin = directoryInput{}, true
				continue
			}
			if entry.Mode.IsRegular() && entry.Mode.Perm()&0400 == 0 {
				return redirectError(call, target, fs.ErrPermission)
			}
			contents, err := fsys.ReadFile(ctx, resolved)
			if err != nil {
				return redirectError(call, target, err)
			}
			inputPath := fsys.Abs(resolved)
			call.HasStdin = true
			if inputPath == vfs.NullDevice {
				// /dev/null has no regular-file metadata for utilities
				// that inspect their input descriptor, such as wc.
				call.Stdin = strings.NewReader("")
			} else {
				openedInput = r.redirectFile(inputPath).openInput(contents)
				call.Stdin = openedInput
			}
			continue
		}
		var writer io.Writer = io.Discard
		appendOutput := redirect.operator == ">>"
		if err := r.openRedirect(ctx, call, target, appendOutput); err != nil {
			return redirectError(call, target, err)
		}
		if fsys.Abs(target) != vfs.NullDevice {
			file := r.redirectFile(fsys.Abs(target))
			file.writers++
			redirections = append(redirections, file)
			checked := &checkedWriter{writer: &redirectWriter{file: file, append: appendOutput}}
			redirectWriters = append(redirectWriters, checked)
			writer = checked
		}
		if redirect.fd == 2 {
			call.Stderr = writer
		} else {
			call.Stdout = writer
		}
	}
	call.status = expansion.status
	if command.group != nil || command.conditional != nil || command.loop != nil || command.selection != nil {
		return r.compound(ctx, command, call, &expansion, ignoreErrexit)
	}
	call.ignoreErrexit = ignoreErrexit
	if command.test != nil {
		return runExtendedTest(ctx, call, &expansion, command.test)
	}
	if len(assignments) > 0 {
		// Assignments before a special builtin persist in the shell. Before
		// any other command they last only for the duration of that command.
		if !specialBuiltins[call.Args[0]] {
			call.temporaryAssignments = make(map[string]savedVariable, len(assignments))
			for name := range assignments {
				call.temporaryAssignments[name] = r.saveVariable(name)
			}
			defer r.restoreVariables(call.temporaryAssignments)
		}
		maps.Copy(fsys.State.Env, assignments)
	}
	if len(call.Args) == 0 && expansion.didSubstitute {
		return expansion.substitutionStatus, ctx.Err()
	}
	code, runErr = r.invoke(ctx, call, ignoreErrexit)
	if runErr != nil {
		return code, runErr
	}
	return code, ctx.Err()
}

func checked(w io.Writer) *checkedWriter {
	if c, ok := w.(*checkedWriter); ok {
		return c
	}
	return &checkedWriter{writer: w}
}

// invoke runs a registered command. A write of the command to a pipeline
// whose reader has finished ends it as SIGPIPE would, with status 141 and
// without a diagnostic, even if the command ignored the failed write or
// reported another failure after it. That ends a utility and nothing else. A
// shell builtin runs in the shell itself, as does the report of an unknown
// command, so there the signal ends the pipeline stage or substitution: the
// error returned says so.
func (e *Engine) invoke(ctx context.Context, call *Call) (int, error) {
	if len(call.Args) == 0 {
		return 0, nil
	}
	name, stdout, stderr := call.Args[0], call.Stdout, call.Stderr
	refusedOut, refusedErr := refusedWrites(stdout), refusedWrites(stderr)
	code, err := e.run(ctx, call)
	refused := refusedWrites(stdout) != refusedOut || refusedWrites(stderr) != refusedErr
	// The refused writes are this command's, or already those of a command
	// that it ran, such as one in a sourced file or after find -exec. They
	// are not also those of a command that runs this one.
	setRefusedWrites(stdout, refusedOut)
	setRefusedWrites(stderr, refusedErr)
	switch _, registered := e.Commands[name]; {
	case err != nil && !isBrokenPipe(err):
		// A limit, a cancellation, exit and the like, or an output that
		// failed for another reason.
		return code, err
	case err == nil && !refused:
		return code, nil
	case pipeBuiltins[name] || !registered:
		return brokenPipeStatus, ErrBrokenPipe
	}
	return brokenPipeStatus, nil
}

func (e *Engine) run(ctx context.Context, call *Call) (int, error) {
	name := call.Args[0]
	call.Args = call.Args[1:]
	handler, ok := e.Commands[name]
	if !ok {
		reason := "command not found"
		if strings.Contains(name, "/") {
			reason = "No such file or directory"
		}
		_, err := fmt.Fprintf(call.Stderr, "%s: %s: %s\n", call.bashLocation(), name, reason)
		return 127, err
	}
	if input, ok := call.Stdin.(*scriptInput); ok {
		call.Stdin = &scriptInput{engine: input.engine, command: name, stderr: call.Stderr}
	}
	err := handler(ctx, call)
	if err == nil {
		return 0, nil
	}
	if exit, ok := errors.AsType[exitError](err); ok {
		return int(exit), nil
	}
	if request, ok := errors.AsType[exitRequest](err); ok {
		return request.status, err
	}
	if request, ok := errors.AsType[returnRequest](err); ok {
		return request.status, err
	}
	if _, ok := errors.AsType[loopRequest](err); ok {
		return 0, err
	}
	if _, ok := errors.AsType[usageError](err); ok {
		if form := e.form(name); form != "" {
			err = fmt.Errorf("%w (supported form: %s)", err, form)
		}
	}
	return report(call.Stderr, name, err)
}

func report(stderr io.Writer, name string, err error) (int, error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || isLimitError(err) || isBrokenPipe(err) {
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
	// Direct output and substitution buffers need an explicit deadline
	// check. Pipes and file redirects check it as part of the write.
	budget *stepBudget
	// refused counts the writes that failed because a pipeline's reader
	// had finished.
	refused int
}

func (w *checkedWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		// Writing nothing fails nowhere, not even on a broken pipe.
		return 0, nil
	}
	if w.err != nil {
		if isBrokenPipe(w.err) {
			w.refused++
		}
		return 0, w.err
	}
	if w.budget != nil {
		if err := commandExpiry(w.budget.ioContext()); err != nil {
			return 0, err
		}
	}
	n, err := w.writer.Write(p)
	if err == nil && n < len(p) {
		err = io.ErrShortWrite
	}
	// A timeout can interrupt just the command using this stream. Its caller
	// can still write here after handling the timeout status.
	if _, expired := err.(*commandTimeout); expired {
		return n, err
	}
	if isBrokenPipe(err) {
		w.refused++
	}
	w.err = err
	return n, err
}

func refusedWrites(w io.Writer) int {
	if checked, ok := w.(*checkedWriter); ok {
		return checked.refused
	}
	return 0
}

func setRefusedWrites(w io.Writer, count int) {
	if checked, ok := w.(*checkedWriter); ok {
		checked.refused = count
	}
}

// ErrIntermediateLimit reports that a pipeline stage, command substitution or
// redirection wrote more than the engine's configured limit.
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

// Bash writes expanded here-documents to a pipe when they fit. Larger
// documents behave like seekable temporary files, including after head.
func hereDocumentInput(body string) io.Reader {
	if len(body) > pipeCapacity {
		return &fileInput{Reader: bytes.NewReader([]byte(body))}
	}
	return strings.NewReader(body)
}

// scriptInput is the script's standard input. Each registered command that
// reads it gets its own, which asks Engine.Stdin for the command's input at
// the first read. Commands run by shell builtins, such as the commands of a
// sourced file, get their own in turn.
type scriptInput struct {
	engine  *Engine
	command string
	stderr  io.Writer
	input   io.Reader
}

func (s *scriptInput) Read(p []byte) (int, error) {
	return s.reader().Read(p)
}

func (s *scriptInput) reader() io.Reader {
	if s.input == nil {
		if s.command != "" && s.engine.Stdin != nil {
			s.input = s.engine.Stdin(s.command, s.stderr)
		}
		if s.input == nil {
			s.input = bytes.NewReader(nil)
		}
	}
	return s.input
}

// Linux can open a directory for reading. A command that never reads
// the descriptor, such as export, still runs normally.
type directoryInput struct{}

func (directoryInput) Read([]byte) (int, error) { return 0, syscall.EISDIR }

// fileInput is standard input redirected from a file. The commands of a
// brace group share it as they would share an open file description, so each
// reads from where the previous one stopped.
type fileInput struct {
	*bytes.Reader
	file *redirectFile
}

// Only redirected files and already-open host inputs can seek. A short
// here-document uses a strings.Reader for storage but behaves like a pipe.
func sharedInputSeeker(stdin io.Reader) io.Seeker {
	switch input := stdin.(type) {
	case *fileInput:
		return input
	case *scriptInput:
		file, _ := input.input.(io.Seeker)
		return file
	}
	return nil
}

// Leave seekable input after the bytes a utility processed.
func restoreReadAhead(stdin io.Reader, unread int64) {
	if file := sharedInputSeeker(stdin); unread > 0 && file != nil {
		// A host pipe can implement Seek but reject it with ESPIPE.
		_, _ = file.Seek(-unread, io.SeekCurrent)
	}
}

type redirectFile struct {
	budget  *stepBudget
	fs      *vfs.FS
	path    string
	limit   int
	data    []byte
	shared  *limitedBuffer // non-nil while borrowing the common input of tee
	dirty   bool
	writers int
	inputs  map[*fileInput]bool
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
	ctx := w.file.budget.ioContext()
	if err := w.prepare(ctx); err != nil {
		return 0, err
	}
	return w.write(ctx, data)
}

func (w *redirectWriter) prepare(ctx context.Context) error {
	file := w.file
	if err := commandExpiry(ctx); err != nil {
		return err
	}
	if w.append {
		if !file.dirty && file.path != "" {
			previous, err := file.fs.ReadFile(ctx, file.path)
			if expiry := commandExpiry(ctx); expiry != nil {
				return expiry
			}
			if err != nil {
				return err
			}
			file.data = previous
		}
		w.offset = len(file.data)
	}
	return nil
}

func (w *redirectWriter) checkSize(n int) error {
	file := w.file
	if len(file.data) > file.limit || n > file.limit-w.offset {
		return fmt.Errorf("%w (%d bytes)", ErrIntermediateLimit, file.limit)
	}
	return nil
}

func (w *redirectWriter) write(ctx context.Context, data []byte) (int, error) {
	if err := w.checkSize(len(data)); err != nil {
		return 0, err
	}
	file := w.file
	if err := file.markWrite(ctx); err != nil {
		return 0, err
	}
	if file.shared != nil {
		file.data, file.shared = bytes.Clone(file.data), nil
	}
	end := w.offset + len(data)
	if end > len(file.data) {
		file.data = append(file.data, make([]byte, end-len(file.data))...)
	}
	copy(file.data[w.offset:end], data)
	w.offset = end
	file.dirty = true
	file.refreshInputs()
	return len(data), nil
}

func redirectError(call *Call, target string, err error) (int, error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || isLimitError(err) {
		return 1, err
	}
	reason, _ := linuxError(err)
	return report(call.Stderr, "", fmt.Errorf("%s: %s: %s", call.bashLocation(), target, reason))
}

func (r *runner) openRedirect(ctx context.Context, c *Call, target string, appendOutput bool) error {
	// Linux rejects a trailing slash on the final name opened for
	// creation, after looking up the parent in its original spelling.
	if strings.HasSuffix(target, "/") {
		parent, leaf := path.Split(strings.TrimRight(target, "/"))
		if leaf != "." && leaf != ".." {
			if parent != "" {
				if _, err := c.statEditPath(ctx, parent); err != nil {
					return err
				}
			}
			return syscall.EISDIR
		}
	}
	fsys := c.FS
	entry, err := c.statEditPath(ctx, target)
	if err != nil && (!errors.Is(err, fs.ErrNotExist) || path.Base(target) == ".") {
		return err
	}
	if err == nil {
		switch {
		case fsys.Abs(target) == vfs.NullDevice:
			return nil
		case entry.Mode.IsDir():
			return syscall.EISDIR
		case !entry.Mode.IsRegular():
			return fmt.Errorf("not a regular file")
		case entry.Mode.Perm()&0200 == 0:
			return fs.ErrPermission
		case appendOutput:
			return nil
		}
	}
	if writeErr := fsys.WriteFile(ctx, target, nil); writeErr != nil {
		return writeErr
	}
	path := fsys.Abs(target)
	if err == nil {
		r.files.replace(path, nil) // truncation takes effect before the next redirect
	} else {
		// A new directory entry cannot refer to an already-open file.
		r.files.unlink(path)
	}
	return nil
}
