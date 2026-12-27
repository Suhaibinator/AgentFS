package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
)

// A pipeline streams. Its stages run as coroutines: each has a goroutine,
// but control passes from one to the next by an explicit hand-off, so exactly
// one stage of the whole script runs at any time and the script stays as
// deterministic as when stages ran one after another. A stage runs until it
// finishes or cannot go on:
//
//   - it writes to a full pipe, and its reader takes over;
//   - it reads from an empty pipe whose writer is still running, and the
//     writer takes over;
//   - it has written output and then run pipeSliceSteps shell steps, or it
//     calls Call.Flush, and the stages after it take over until they have
//     read what it wrote and passed on what they made of it.
//
// Among the stages that can run, the leftmost does. A stage whose output
// fits the pipe therefore finishes before its reader starts, which is the
// order in which stages used to run and the one a real shell most often
// shows for short writers.
//
// When a stage finishes, its reader sees the end of the input after the
// buffered data, and its writer's next write fails with ErrBrokenPipe, the
// counterpart of SIGPIPE: a utility ends with status 141 and the stage goes
// on, while a failed write by a shell builtin ends the stage, as the signal
// ends the subshell that runs a builtin.
//
// When a stage fails with an error that stops the script, the other stages
// end where they are: their contexts are cancelled, their reads, writes and
// steps fail, and nothing they print is written.

const (
	// pipeCapacity is how much a pipe holds before its writer waits, the
	// default capacity of a Linux pipe.
	pipeCapacity = 64 << 10
	// pipeSliceSteps is how many steps a stage runs with unread output
	// before its reader gets a turn. Without it a shell loop that writes a
	// little each time could use the script's whole step budget before a
	// reader such as head saw the first line.
	pipeSliceSteps = 128
	// maxLiveStages bounds the stages that have started and not finished,
	// across nested pipelines, and so the goroutines and pipe buffers of a
	// script.
	maxLiveStages = 256
	// brokenPipeStatus is the status of a command ended by SIGPIPE.
	brokenPipeStatus = 128 + 13
)

// ErrBrokenPipe reports a write to a pipeline whose reader has finished. The
// engine ends the command that wrote with status 141 and without a
// diagnostic, as SIGPIPE ends a process, whether the command returns the
// error or ignores it. A command that prints its own diagnostics should not
// print this one.
var ErrBrokenPipe = errors.New("broken pipe")

// errPipelineStopped ends the other stages of a pipeline after a stage
// failed with an error that stops the script. It is a cancellation, which
// commands pass on without a diagnostic, and it is never reported.
var errPipelineStopped = fmt.Errorf("pipeline stopped: %w", context.Canceled)

// isBrokenPipe reports whether err is a failed write to a finished reader.
// Errors that stop the script take precedence.
func isBrokenPipe(err error) bool {
	return errors.Is(err, ErrBrokenPipe) && !isLimitError(err) &&
		!errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
}

// writeFailure is the error that stopped writes to w, unless the writes
// stopped because a pipeline's reader had finished, which ends a command but
// not the script.
func writeFailure(w *checkedWriter) error {
	if isBrokenPipe(w.err) {
		return nil
	}
	return w.err
}

type pipeWait uint8

const (
	waitNone  pipeWait = iota
	waitData           // a reader waits for data or for the writer to finish
	waitSpace          // a writer waits for room in a full pipe
	waitDrain          // a writer waits until the later stages have read everything
)

// pipe connects two stages. Only the running stage touches it.
type pipe struct {
	run      *pipelineRun
	reader   *stage
	data     []byte
	offset   int // start of the unread data
	written  int // bytes ever written, bounded by limit
	capacity int
	limit    int
	// writerDone and readerDone record that the stage at that end finished.
	writerDone, readerDone bool
}

func (p *pipe) unread() int { return len(p.data) - p.offset }

func (p *pipe) ready(wait pipeWait) bool {
	switch wait {
	case waitData:
		return p.unread() > 0 || p.writerDone
	case waitSpace:
		// Half the pipe, not one byte: a writer that waited has room for
		// more than a sliver when its turn comes.
		return p.unread() <= p.capacity/2 || p.readerDone
	case waitDrain:
		return p.undrained() == nil
	}
	return true
}

// undrained returns the pipe where something the writer wrote is still on
// its way, or nil: the reader has read it all, and the stages after the
// reader have read all it wrote in turn, up to a stage that has finished.
// The reader's output is taken to go where its pipeline's does, through the
// pipelines around it, which holds unless a redirection sends it elsewhere.
func (p *pipe) undrained() *pipe {
	for ; p != nil && !p.readerDone; p = p.reader.output() {
		if p.unread() > 0 {
			return p
		}
	}
	return nil
}

// stopError is the error for a read or write of the pipe by the running
// stage once that stage is to end. The pipe may belong to a pipeline further
// out that has not stopped.
func (p *pipe) stopError() error {
	st := p.run.r.budget.running
	if st == nil {
		// Unreachable: only stages hold the ends of a pipe.
		return fmt.Errorf("%w: pipe used outside its pipeline", errPipelineStopped)
	}
	return st.stopError()
}

// stopError interrupts I/O when the active command times out or a pipeline
// around it stops. A command timeout only interrupts its own use of a pipe.
func (st *stage) stopError() error {
	for s := st; s != nil; s = s.run.outer {
		if s.run.stopped != nil {
			if expiry, ok := s.run.stopped.(*commandTimeout); ok {
				return expiry
			}
			return errPipelineStopped
		}
	}
	if err := st.ctx.Err(); err != nil {
		if expiry, ok := context.Cause(st.ctx).(*commandTimeout); ok {
			return expiry
		}
		return err
	}
	return nil
}

// stageOutput is the standard output or error that a stage shares with the
// shell that runs the pipeline. A stage that is to end writes nothing more
// to it, whatever its commands report on their way out.
type stageOutput struct {
	stage  *stage
	writer io.Writer
}

func (o stageOutput) Write(data []byte) (int, error) {
	if err := o.stage.stopError(); err != nil {
		return 0, err
	}
	return o.writer.Write(data)
}

// block suspends the running stage until the pipe is ready for wait or the
// stage is to end. Callers check both again afterwards.
func (p *pipe) block(wait pipeWait) {
	st := p.run.r.budget.running
	st.suspend(p, wait, st.ctx)
}

func (st *stage) suspend(p *pipe, wait pipeWait, wake context.Context) {
	st.waitCtx = wake
	st.events <- stageEvent{wait: wait, pipe: p}
	<-st.resume
	st.waitCtx = nil
}

type pipeReader struct{ pipe *pipe }

func (r pipeReader) Read(data []byte) (int, error) {
	p := r.pipe
	for len(data) > 0 {
		if err := p.stopError(); err != nil {
			return 0, err
		}
		if p.unread() > 0 {
			n := copy(data, p.data[p.offset:])
			p.offset += n
			if p.unread() == 0 {
				p.data, p.offset = p.data[:0], 0
			}
			return n, nil
		}
		if p.writerDone {
			return 0, io.EOF
		}
		p.block(waitData)
	}
	return 0, nil
}

// ReadByte serves the read builtin, which takes one byte at a time.
func (r pipeReader) ReadByte() (byte, error) {
	var one [1]byte
	if _, err := r.Read(one[:]); err != nil {
		return 0, err
	}
	return one[0], nil
}

type pipeWriter struct{ pipe *pipe }

func (w pipeWriter) Write(data []byte) (int, error) {
	p := w.pipe
	written := 0
	for len(data) > 0 {
		if err := p.stopError(); err != nil {
			return written, err
		}
		if p.readerDone {
			return written, ErrBrokenPipe
		}
		if len(data) > p.limit-p.written {
			return written, fmt.Errorf("%w (%d bytes)", ErrIntermediateLimit, p.limit)
		}
		room := p.capacity - p.unread()
		if room == 0 {
			p.block(waitSpace)
			continue
		}
		if p.offset > 0 {
			p.data = p.data[:copy(p.data, p.data[p.offset:])]
			p.offset = 0
		}
		n := min(room, len(data))
		if need := len(p.data) + n; need > cap(p.data) {
			// Grow like append, but never beyond the pipe's capacity.
			grown := make([]byte, len(p.data), min(p.capacity, max(need, 2*cap(p.data))))
			copy(grown, p.data)
			p.data = grown
		}
		p.data = append(p.data, data[:n]...)
		p.written += n
		written += n
		data = data[n:]
	}
	return written, nil
}

// flush waits until the later stages have read everything written so far.
func (w pipeWriter) flush() error {
	p := w.pipe
	for {
		if err := p.stopError(); err != nil {
			return err
		}
		if p.readerDone {
			return ErrBrokenPipe
		}
		if p.undrained() == nil {
			return nil
		}
		p.block(waitDrain)
	}
}

// Flush gives the later stages of a pipeline their turn to read what the
// command has written to Stdout, and returns ErrBrokenPipe once the next
// stage has finished and so reads no more. A command should return that
// error. Flush does nothing when Stdout is not a pipe.
//
// Stages take turns, and the reader's turn otherwise comes when the pipe is
// full. So a command calls Flush before work that is wasted if nobody reads
// its output, such as requesting the next page from a remote service: git
// log | head -n 3 then requests one page of history. Like the write it
// stands in for, Flush ends the command with status 141 once the reader has
// finished, so a command calls it only when it has more to write.
func (c *Call) Flush() error {
	for w := c.Stdout; ; {
		switch writer := w.(type) {
		case *checkedWriter:
			if writer.err != nil {
				return writer.err
			}
			w = writer.writer
		case stageOutput:
			w = writer.writer
		case pipeWriter:
			return writer.flush()
		default:
			return nil
		}
	}
}

// stage is one command of a running pipeline.
type stage struct {
	run     *pipelineRun
	index   int
	in, out *pipe // nil at the ends of the pipeline

	started, done bool
	wait          pipeWait // what a suspended stage waits for
	waitPipe      *pipe
	waitCtx       context.Context // an expired command can resume before the pipe is ready
	resume        chan struct{}   // the scheduler hands control to the stage
	events        chan stageEvent // the stage hands control back
	slice         int             // budget.used when the stage last got control
	// ctx follows the active command, including a nested timeout. cancel
	// always ends the entire stage when it finishes or is to end.
	ctx    context.Context
	cancel context.CancelFunc

	// The stage's shell state while another stage runs. A stage is a
	// subshell: it has its own directory, variables and functions.
	shell     *runner // the innermost subshell running in this stage
	cwd       string
	env       map[string]string
	functions map[string][]byte

	code int
	err  error
}

// stageEvent is why a stage handed control back: it waits on a pipe, or with
// done set it finished.
type stageEvent struct {
	wait  pipeWait
	pipe  *pipe
	done  bool
	panic any
}

// pipelineRun schedules the stages of one pipeline. It runs on the goroutine
// of the shell that invoked the pipeline.
type pipelineRun struct {
	r             *runner
	ctx           context.Context
	commands      []simpleCommand
	io            streams
	status        int
	ignoreErrexit bool
	stages        []*stage
	// outer is the stage whose shell runs this pipeline, or nil.
	outer *stage
	// The invoking shell's state, restored whenever no stage runs.
	cwd       string
	env       map[string]string
	functions map[string][]byte

	stopped     error // the first error that stops the script
	stoppedCode int
	panicked    *stageEvent
}

// stream runs a pipeline of several commands. It returns each stage's status.
func (r *runner) stream(ctx context.Context, commands []simpleCommand, io streams, status int, ignoreErrexit bool) ([]int, error) {
	state := r.fsys.State
	run := &pipelineRun{
		r: r, ctx: ctx, commands: commands, io: io, status: status, ignoreErrexit: ignoreErrexit,
		outer: r.budget.running, cwd: state.Cwd, env: state.Env, functions: state.Functions,
	}
	r.savedCwds[&run.cwd] = savedWorkingDir{r, run.env}
	defer delete(r.savedCwds, &run.cwd)
	capacity := r.pipeCapacity(len(commands))
	run.stages = make([]*stage, len(commands))
	for i := range commands {
		st := &stage{
			run: run, index: i, resume: make(chan struct{}), events: make(chan stageEvent),
			env: run.env, functions: run.functions,
		}
		if i > 0 {
			st.in = run.stages[i-1].out
			st.in.reader = st
		}
		if i < len(commands)-1 {
			st.out = &pipe{run: run, capacity: capacity, limit: r.limit}
		}
		run.stages[i] = st
	}
	run.schedule()
	if run.panicked != nil {
		// The stage's panic continues in the shell that ran the pipeline,
		// with its own value, now that the other stages have ended.
		panic(run.panicked.panic)
	}
	codes := make([]int, len(run.stages))
	if run.stopped != nil {
		codes[len(codes)-1] = run.stoppedCode
		return codes, run.stopped
	}
	for i, st := range run.stages {
		codes[i] = st.code
	}
	return codes, nil
}

// pipeCapacity is how much each pipe between the given number of stages
// holds. The pipes of one pipeline together hold at most the intermediate
// limit.
func (r *runner) pipeCapacity(stages int) int {
	return max(1, min(pipeCapacity, r.limit/(stages-1)))
}

// schedule gives control to the leftmost stage that can run, until every
// stage has finished.
//
// A stage that cannot run waits for a stage of this pipeline or for a pipe
// of an enclosing one. A reader waits on an empty pipe for its writer, to its
// left. A writer waits on a pipe with unread data for the pipe's reader, to
// its right, or, when it waits for its output to drain, for the reader of
// the first pipe further on that still holds some. The leftmost stage that
// has not finished therefore waits on nothing to its left, and following
// the waits to the right ends at a stage that can run or that waits outside.
// So when no stage can run, one waits outside, and this shell waits on that
// pipe in its turn: it is a stage of the enclosing pipeline, or runs in one.
func (run *pipelineRun) schedule() {
	for {
		if run.stopped == nil {
			if err := run.ctx.Err(); err != nil {
				run.stop(1, err)
			}
		}
		if st := run.next(); st != nil {
			run.advance(st)
			continue
		}
		outside, wait, wake := run.waitingOutside()
		if outside == nil {
			return
		}
		// If the stage this shell is, or runs in, is to end, so are the
		// stages here.
		if err := outside.stopError(); err != nil {
			run.stop(1, err)
			continue
		}
		run.outer.suspend(outside, wait, wake)
	}
}

// advance runs st until it waits or finishes.
func (run *pipelineRun) advance(st *stage) {
	event := run.switchTo(st)
	if !event.done {
		st.wait, st.waitPipe = event.wait, event.pipe
		return
	}
	run.finish(st)
	st.cancel()
	if event.panic != nil && run.panicked == nil {
		run.panicked = &event
		run.stop(1, errPipelineStopped)
	}
	if st.err != nil {
		run.stop(st.code, st.err)
	}
}

// waitingOutside returns the pipe of an enclosing pipeline that the leftmost
// stage waiting on one waits on, when no stage can run. It returns nil when
// every stage has finished.
func (run *pipelineRun) waitingOutside() (*pipe, pipeWait, context.Context) {
	unfinished := false
	var outside *pipe
	var wait pipeWait
	// Wake the enclosing stage for the earliest deadline in this pipeline,
	// even when a different stage chose the pipe we are waiting on.
	wake := run.ctx
	deadline, _ := wake.Deadline()
	for _, st := range run.stages {
		if st.done {
			continue
		}
		unfinished = true
		if d, ok := st.waitCtx.Deadline(); ok && (deadline.IsZero() || d.Before(deadline)) {
			wake, deadline = st.waitCtx, d
		}
		p := st.waitPipe
		if p != nil && st.wait == waitDrain {
			p = p.undrained()
		}
		if outside == nil && p != nil && p.run != run {
			outside, wait = p, st.wait
		}
	}
	if outside != nil {
		return outside, wait, wake
	}
	if unfinished {
		// Unreachable by the argument above. Stopping ends the stages,
		// where waiting for a turn that never comes would hang the script.
		run.stop(1, fmt.Errorf("%w: no pipeline stage can run", ErrExecutionLimit))
		for st := run.next(); st != nil; st = run.next() {
			run.advance(st)
		}
	}
	return nil, waitNone, nil
}

// stop records the error that stops the script and ends the stages that
// have started: see stage.stopError.
func (run *pipelineRun) stop(code int, err error) {
	if run.stopped != nil {
		return
	}
	// A timeout around this entire pipeline also interrupts stages waiting
	// on an outer pipe. That pipe remains usable by the timeout's caller.
	if expiry, ok := context.Cause(run.ctx).(*commandTimeout); ok && isContextInterruption(err) {
		err = expiry
	}
	run.stopped, run.stoppedCode = err, code
	for _, st := range run.stages {
		if st.cancel != nil {
			st.cancel()
		}
	}
}

func (run *pipelineRun) next() *stage {
	for _, st := range run.stages {
		switch {
		case st.done:
		case !st.started && run.stopped != nil:
			// As before pipelines streamed, no stage starts after an
			// error that stops the script.
			run.finish(st)
		case !st.started, run.stopped != nil, st.wait == waitNone, st.waitCtx.Err() != nil, st.waitPipe.ready(st.wait):
			return st
		}
	}
	return nil
}

func (run *pipelineRun) finish(st *stage) {
	st.done = true
	if st.in != nil {
		st.in.readerDone, st.in.data, st.in.offset = true, nil, 0
	}
	if st.out != nil {
		st.out.writerDone = true
	}
}

// switchTo runs st until it hands control back. The stage sees its own
// shell state, and this shell's state returns when it stops.
func (run *pipelineRun) switchTo(st *stage) stageEvent {
	budget, state := run.r.budget, run.r.fsys.State
	if st.started {
		delete(run.r.savedCwds, &st.cwd)
	} else {
		// An earlier stage may have moved the invoking shell's directory.
		st.cwd = run.cwd
	}
	state.Cwd, state.Env, state.Functions = st.cwd, st.env, st.functions
	budget.running, st.slice = st, budget.used
	st.wait, st.waitPipe = waitNone, nil
	if st.started {
		st.resume <- struct{}{}
	} else {
		st.started = true
		st.ctx, st.cancel = context.WithCancel(run.ctx)
		go st.main()
	}
	event := <-st.events
	budget.running = run.outer
	st.cwd, st.env, st.functions = state.Cwd, state.Env, state.Functions
	if !event.done {
		run.r.savedCwds[&st.cwd] = savedWorkingDir{st.shell, st.env}
	}
	state.Cwd, state.Env, state.Functions = run.cwd, run.env, run.functions
	return event
}

// main is the stage's goroutine. Its last act is to hand control back.
func (st *stage) main() {
	event := stageEvent{done: true}
	defer func() {
		if value := recover(); value != nil {
			event.panic = value
		}
		st.events <- event
	}()
	st.code, st.err = st.execute()
}

func (st *stage) execute() (int, error) {
	run := st.run
	r, budget := run.r, run.r.budget
	if budget.stages >= maxLiveStages {
		return 1, fmt.Errorf("%w: more than %d pipeline stages running at once", ErrExecutionLimit, maxLiveStages)
	}
	budget.stages++
	defer func() { budget.stages-- }()
	// The scheduler restores the invoking shell's state when the stage
	// stops, so the stage only has to take its own copy.
	state := r.fsys.State
	state.Env, state.Functions = maps.Clone(state.Env), maps.Clone(state.Functions)
	child := *r
	child.locals = maps.Clone(r.locals)
	st.shell = &child
	if err := budget.take(st.ctx); err != nil {
		return 1, err
	}

	out, diagnostics := &checkedWriter{writer: stageOutput{st, run.io.stdout}}, &checkedWriter{writer: stageOutput{st, run.io.stderr}}
	if st.out != nil {
		out = &checkedWriter{writer: pipeWriter{st.out}}
	}
	call := &Call{FS: r.fsys, Stdin: run.io.stdin, HasStdin: run.io.hasStdin, Stdout: out, Stderr: diagnostics, shell: &child, status: run.status}
	if st.in != nil {
		call.Stdin, call.HasStdin = pipeReader{st.in}, true
	}
	if call.Stdin == nil {
		call.Stdin = bytes.NewReader(nil)
	}
	code, err := child.command(st.ctx, run.commands[st.index], call, run.ignoreErrexit)
	code, err = subshellStatus(code, err)
	return code, errors.Join(err, writeFailure(out), writeFailure(diagnostics))
}

// output is the pipe that the stage's output goes to: its own, or that of
// the stage around it whose pipeline it ends.
func (st *stage) output() *pipe {
	for ; st != nil; st = st.run.outer {
		if st.out != nil {
			return st.out
		}
	}
	return nil
}

// timeSlice gives the later stages a turn when the running stage, or a stage
// around it, has had control for pipeSliceSteps steps and has output on its
// way.
func (st *stage) timeSlice(used int) error {
	for s := st; s != nil; s = s.run.outer {
		if used-s.slice < pipeSliceSteps {
			continue
		}
		s.slice = used
		if p := s.output(); p != nil && p.undrained() != nil && p.stopError() == nil {
			p.block(waitDrain)
			if err := st.stopError(); err != nil {
				return err
			}
		}
	}
	return nil
}
