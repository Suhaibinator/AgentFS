package shell

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"strconv"
	"strings"
)

// ErrExecutionLimit reports exhaustion of the script's step, time or nesting budget.
var ErrExecutionLimit = errors.New("shell execution limit exceeded")

type stepBudget struct {
	used, limit int
	// ctx follows the active command outside pipelines. Inside a pipeline
	// each stage keeps its own context across scheduler handoffs.
	ctx context.Context
	// running is the pipeline stage that has control, or nil outside
	// pipelines, and stages counts those started and not finished. The
	// budget is the one object every shell of a script shares.
	running *stage
	stages  int
	// Subshells and pipeline stages take turns using this script's globs.
	casePatterns map[casePatternKey]*shellPattern
}

func (b *stepBudget) ioContext() context.Context {
	if b.running != nil {
		return b.running.ctx
	}
	return b.ctx
}

func (b *stepBudget) take(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.used >= b.limit {
		return fmt.Errorf("%w: step budget exhausted (%d steps)", ErrExecutionLimit, b.limit)
	}
	b.used++
	if st := b.running; st != nil {
		// A stage of a pipeline that has stopped takes no further step.
		if err := st.stopError(); err != nil {
			return err
		}
		return st.timeSlice(b.used)
	}
	return nil
}

func executionContextError(parent, execution context.Context) error {
	if err := parent.Err(); err != nil {
		return err
	}
	return context.Cause(execution)
}

func (r *runner) enter() error {
	if r.depth >= maxEvaluatorDepth {
		return fmt.Errorf("%w: evaluator nesting exceeds %d", ErrExecutionLimit, maxEvaluatorDepth)
	}
	r.depth++
	return nil
}

type returnRequest struct{ status int }

func (r returnRequest) Error() string { return fmt.Sprintf("function return %d", r.status) }

type loopRequest struct {
	levels       int
	continueLoop bool
}

func (r loopRequest) Error() string {
	if r.continueLoop {
		return "continue loop"
	}
	return "break loop"
}

func isShellFlow(err error) bool {
	if isLimitError(err) {
		return false
	}
	_, exiting := errors.AsType[exitRequest](err)
	_, returning := errors.AsType[returnRequest](err)
	_, jumping := errors.AsType[loopRequest](err)
	return exiting || returning || jumping || isBrokenPipe(err)
}

// Substitutions run synchronously in a shell with its own variables,
// functions, options and working directory, as pipeline stages do in turns
// (see pipe.go). The virtual filesystem, step budget and parsed-source cache
// are shared with the invoking shell.
func (r *runner) subshell() (*runner, func()) {
	state := r.fsys.State
	cwd, env, functions := state.Cwd, state.Env, state.Functions
	r.savedCwds[&cwd] = savedWorkingDir{r, env}
	state.Env, state.Functions = maps.Clone(env), maps.Clone(functions)
	child := *r
	child.locals = maps.Clone(r.locals)
	st := r.budget.running
	if st != nil {
		st.shell = &child
	}
	return &child, func() {
		delete(r.savedCwds, &cwd)
		if st != nil {
			st.shell = r
		}
		state.Cwd, state.Env, state.Functions = cwd, env, functions
	}
}

// checkUtility checks the target of timeout or xargs before invocation.
// A lookup failure is distinct from a registered command exiting 126 or 127.
// Some shell builtins (e.g. printf and test) also exist as utilities.
func (c *Call) checkUtility(ctx context.Context, caller, name string) (int, error) {
	switch name {
	case "cd", "help", "local", "read", "source":
	default:
		if !specialBuiltins[name] && c.shell.engine.Commands[name] != nil {
			return 0, nil
		}
	}
	status, message := 127, fmt.Sprintf("command not found: %q", name)
	if strings.Contains(name, "/") {
		_, err := c.FS.Stat(ctx, name)
		if err == nil {
			status, message = 126, fmt.Sprintf("cannot execute virtual path %q", name)
		} else if ctx.Err() != nil || isLimitError(err) {
			return 1, err
		} else if !errors.Is(err, fs.ErrNotExist) {
			status, message = 126, err.Error()
		}
	}
	_, err := fmt.Fprintln(c.Stderr, caller+":", message)
	return status, err
}

// invokeUtility runs an already expanded command in its own shell state,
// sharing the script's filesystem, budgets and streams. Like an external
// utility, find -exec, timeout and xargs bypass shell functions.
func (c *Call) invokeUtility(ctx context.Context, args []string) (int, error) {
	if err := c.shell.budget.take(ctx); err != nil {
		return 1, err
	}
	child, restore := c.shell.subshell()
	defer restore()
	if err := child.enter(); err != nil {
		return 1, err
	}
	call := *c
	call.shell, call.Args = child, args
	// find flushes before -exec. Its child inherits the descriptor and
	// manages its own output buffering.
	if out, ok := call.Stdout.(*bufferedUtilityOutput); ok {
		if err := out.Flush(); err != nil {
			return 1, err
		}
		call.Stdout = out.dst
	}
	return subshellStatus(child.engine.invoke(ctx, &call))
}

func subshellStatus(code int, err error) (int, error) {
	if isLimitError(err) {
		return 1, err
	}
	if isBrokenPipe(err) {
		// A builtin wrote to a finished reader: SIGPIPE ends this shell.
		return brokenPipeStatus, nil
	}
	if exit, ok := errors.AsType[exitRequest](err); ok {
		return exit.status, nil
	}
	if ret, ok := errors.AsType[returnRequest](err); ok {
		return ret.status, nil
	}
	// A jump to a loop outside this shell ends the child locally.
	if _, ok := errors.AsType[loopRequest](err); ok {
		return 0, nil
	}
	return code, err
}

// isLimitError reports an error that stops the script: a limit, or the end
// of a pipeline that another stage's such error stopped.
func isLimitError(err error) bool {
	return errors.Is(err, ErrExecutionLimit) || errors.Is(err, ErrIntermediateLimit) || errors.Is(err, errPipelineStopped)
}

func (r *runner) expansion(call *Call) expansion {
	return expansion{
		fs: r.fsys, status: call.status, nounset: r.nounset, positionals: r.positionals, localPWD: r.localPWD,
		budget: r.budget,
		substitute: func(ctx context.Context, body []pipeline, status int, assigned map[string]string) (string, int, error) {
			if err := r.budget.take(ctx); err != nil {
				return "", 1, err
			}
			child, restore := r.subshell()
			defer restore()
			if err := child.enter(); err != nil {
				return "", 1, err
			}
			// Default Bash clears errexit for command substitutions. A
			// failed substitution still sets the enclosing assignment's status.
			child.errexit = false
			maps.Copy(child.fsys.State.Env, assigned)
			buffer := &limitedBuffer{limit: r.limit}
			io := call.streams()
			io.stdout = &checkedWriter{writer: buffer, budget: r.budget}
			code, err := child.list(ctx, body, io, status, call.ignoreErrexit)
			code, err = subshellStatus(code, err)
			return buffer.String(), code, errors.Join(err, io.stdout.err, writeFailure(io.stderr))
		},
	}
}

// An unset parameter under set -u stops a noninteractive shell.
func expansionFailure(call *Call, err error) (int, error) {
	call.compoundStatus = false
	_, fatal := errors.AsType[unsetError](err)
	_, failed := errors.AsType[parameterFailure](err)
	code, err := report(call.Stderr, "", err)
	if err == nil && fatal {
		return 127, exitRequest{status: 127}
	}
	if err == nil && failed {
		return 1, exitRequest{status: 1}
	}
	return code, err
}

func (c *Call) streams() streams {
	return streams{stdin: c.Stdin, hasStdin: c.HasStdin, stdout: checked(c.Stdout), stderr: checked(c.Stderr)}
}

func (r *runner) compound(ctx context.Context, command simpleCommand, call *Call, expand *expansion, ignoreErrexit bool) (int, error) {
	if err := r.enter(); err != nil {
		return 1, err
	}
	defer func() { r.depth-- }()
	io := call.streams()
	status := call.status
	// Nested lists decide errexit for the commands they run. A compound command
	// can return a failure from an AND-OR prefix that was exempt from errexit.
	call.compoundStatus = true
	switch {
	case command.conditional != nil:
		for _, branch := range command.conditional.branches {
			code, err := r.list(ctx, branch.condition, io, status, true)
			if err != nil {
				return code, err
			}
			status = code
			if status == 0 {
				return r.list(ctx, branch.body, io, status, ignoreErrexit)
			}
		}
		if command.conditional.otherwise != nil {
			return r.list(ctx, command.conditional.otherwise, io, status, ignoreErrexit)
		}
		return 0, nil
	case command.loop != nil:
		return r.loop(ctx, command.loop, call, expand, io, ignoreErrexit)
	case command.selection != nil:
		subject, err := expand.fields(ctx, command.selection.subject, false)
		if err != nil {
			return expansionFailure(call, err)
		}
		for _, arm := range command.selection.arms {
			for _, pattern := range arm.patterns {
				matched, err := expand.caseMatch(ctx, pattern, subject[0].value)
				if err != nil {
					return expansionFailure(call, err)
				}
				if matched {
					if len(arm.body) == 0 {
						return 0, nil
					}
					return r.list(ctx, arm.body, io, expand.status, ignoreErrexit)
				}
			}
		}
		return 0, nil
	default:
		return r.list(ctx, command.group, io, expand.status, ignoreErrexit)
	}
}

func (r *runner) loop(ctx context.Context, loop *loopClause, call *Call, expand *expansion, io streams, ignoreErrexit bool) (int, error) {
	values := r.positionals
	if loop.kind == "for" && !loop.positional {
		values = nil
		for _, word := range loop.words {
			fields, err := expand.words(ctx, word)
			if err != nil {
				return expansionFailure(call, err)
			}
			values = append(values, fields...)
		}
	}
	r.loopDepth++
	defer func() { r.loopDepth-- }()
	status, result := expand.status, 0
	for i := 0; loop.kind != "for" || i < len(values); i++ {
		if err := r.budget.take(ctx); err != nil {
			return 1, err
		}
		var err error
		if loop.kind == "for" {
			r.fsys.State.Env[loop.name] = values[i]
		} else {
			status, err = r.list(ctx, loop.condition, io, status, true)
			if err == nil && (status == 0) != (loop.kind == "while") {
				break
			}
		}
		if err == nil {
			status, err = r.list(ctx, loop.body, io, status, ignoreErrexit)
		}
		result = status
		if jump, ok := errors.AsType[loopRequest](err); ok {
			if jump.levels > 1 {
				jump.levels--
				return status, jump
			}
			if jump.continueLoop {
				continue
			}
			break
		}
		if err != nil {
			return status, err
		}
	}
	return result, nil
}

func (r *runner) define(definition *functionDefinition) {
	state := r.fsys.State
	if state.Functions == nil {
		state.Functions = make(map[string][]byte)
	}
	if definition.source != string(state.Functions[definition.name]) {
		state.Functions[definition.name] = []byte(definition.source)
	}
	r.parsed[definition.name] = definition
}

func (r *runner) function(name string, source []byte) (*functionDefinition, error) {
	if definition := r.parsed[name]; definition != nil && definition.source == string(source) {
		return definition, nil
	}
	text := string(source)
	program, err := parse(text)
	if err != nil {
		return nil, fmt.Errorf("invalid saved function %q: %w", name, err)
	}
	if len(program) == 1 && len(program[0].commands) == 1 {
		definition := program[0].commands[0].function
		if definition != nil && definition.name == name {
			definition.source = text // keep the saved bytes as the cache key
			r.parsed[name] = definition
			return definition, nil
		}
	}
	return nil, fmt.Errorf("invalid saved function %q: expected one matching definition", name)
}

func (r *runner) invoke(ctx context.Context, call *Call, ignoreErrexit bool) (int, error) {
	if len(call.Args) == 0 || specialBuiltins[call.Args[0]] {
		return r.engine.invoke(ctx, call)
	}
	name := call.Args[0]
	source, exists := r.fsys.State.Functions[name]
	if !exists {
		return r.engine.invoke(ctx, call)
	}
	if err := r.budget.take(ctx); err != nil {
		return 1, err
	}
	if err := r.enter(); err != nil {
		return 1, err
	}
	defer func() { r.depth-- }()
	definition, err := r.function(name, source)
	if err != nil {
		return report(call.Stderr, name, err)
	}
	positionals, loopDepth, inFunction := r.positionals, r.loopDepth, r.inFunction
	defer func() { r.positionals, r.loopDepth, r.inFunction = positionals, loopDepth, inFunction }()
	r.positionals, r.loopDepth, r.inFunction = call.Args[1:], 0, true
	outerLocals, outerAssignments, outerPWD := r.locals, r.functionAssignments, r.localPWD
	r.locals = make(map[string]savedVariable)
	// An uninitialized local can inherit a temporary assignment from
	// any active caller. Keep each function frame's set independent.
	if len(call.temporaryAssignments) > 0 {
		r.functionAssignments = call.temporaryAssignments
		if _, prefixed := call.temporaryAssignments["PWD"]; prefixed {
			r.localPWD = true
		}
		if len(outerAssignments) > 0 {
			r.functionAssignments = maps.Clone(outerAssignments)
			maps.Copy(r.functionAssignments, call.temporaryAssignments)
		}
	}
	defer func() {
		r.restoreVariables(r.locals)
		r.locals, r.functionAssignments, r.localPWD = outerLocals, outerAssignments, outerPWD
	}()
	frame := *call
	frame.Args = nil
	code, err := r.command(ctx, definition.command, &frame, ignoreErrexit)
	if isLimitError(err) {
		return 1, err
	}
	if ret, ok := errors.AsType[returnRequest](err); ok {
		return ret.status, nil
	}
	return code, err
}

func returnBuiltin(_ context.Context, c *Call) error {
	if !c.shell.inFunction && c.shell.sourceDepth == 0 {
		return usageErrorf("only available in a function or a sourced file")
	}
	status := c.status
	if len(c.Args) > 1 {
		return usageErrorf("expected at most one status")
	}
	if len(c.Args) == 1 {
		n, err := strconv.ParseInt(c.Args[0], 10, 64)
		if err != nil {
			return usageErrorf("numeric status required: %q", c.Args[0])
		}
		status = int(uint8(n))
	}
	return returnRequest{status: status}
}

func loopBuiltin(continueLoop bool) Command {
	return func(_ context.Context, c *Call) error {
		if c.shell.loopDepth == 0 {
			return nil
		}
		levels := 1
		if len(c.Args) > 1 {
			return usageErrorf("expected at most one level")
		}
		if len(c.Args) == 1 {
			var err error
			levels, err = strconv.Atoi(c.Args[0])
			if err != nil || levels < 1 {
				return usageErrorf("expected a positive level, got %q", c.Args[0])
			}
		}
		return loopRequest{levels: min(levels, c.shell.loopDepth), continueLoop: continueLoop}
	}
}
