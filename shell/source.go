package shell

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// sourceBuiltin returns . or source, which run a file from the virtual
// filesystem in the current shell, so its variables, functions, directory
// and options persist. A name without a slash is read relative to the current
// directory: there are no script files on a PATH to search.
//
// . is a POSIX special builtin: an unreadable file, a syntax error or a
// missing operand stops the script, as in a noninteractive sh. source follows
// bash, which reports the error and continues with a failure status.
func sourceBuiltin(name string) Command {
	return func(ctx context.Context, c *Call) error {
		if c.shell == nil {
			return fmt.Errorf("only available in a shell script")
		}
		return c.shell.source(ctx, c, name)
	}
}

func (r *runner) source(ctx context.Context, c *Call, name string) error {
	fail := func(status int, message string) error {
		if err := writeText(c.Stderr, name+": "+message+"\n"); err != nil {
			return err
		}
		if name == "." {
			return exitRequest{status: status}
		}
		return Exit(status)
	}
	args := c.Args
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		return fail(2, "filename argument required (supported form: "+commandForms[name]+")")
	}
	file := args[0]
	if file == "" {
		return fail(1, "empty file name")
	}
	data, err := r.fsys.ReadFile(ctx, file)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return fail(1, err.Error())
	}
	// Unlike sh, which runs a file as it reads it, the whole file is parsed
	// first, so a syntax error runs none of it. The script size limit applies.
	program, err := parse(string(data))
	if err != nil {
		return fail(2, file+": "+err.Error())
	}
	if err := r.budget.take(ctx); err != nil {
		return err
	}
	if err := r.enter(); err != nil {
		return err
	}
	defer func() { r.depth-- }()
	if len(program) == 0 {
		return nil
	}
	// Operands after the file become its positional parameters, as in bash,
	// and the caller's return when it finishes.
	if len(args) > 1 {
		positionals := r.positionals
		defer func() { r.positionals = positionals }()
		r.positionals = slices.Clone(args[1:])
	}
	r.sourceDepth++
	defer func() { r.sourceDepth-- }()
	status, err := r.list(ctx, program, c.streams(), c.status, c.ignoreErrexit)
	if ret, ok := errors.AsType[returnRequest](err); ok {
		return Exit(ret.status)
	}
	if err != nil {
		return err
	}
	return Exit(status)
}
