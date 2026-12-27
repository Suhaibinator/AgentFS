package shell

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// Shell builtins change the state of the running script rather than the
// workspace, so they reach the script through Call.shell.
func builtinCommands() map[string]Command {
	return map[string]Command{
		":":     func(context.Context, *Call) error { return nil },
		"break": loopBuiltin(false), "continue": loopBuiltin(true), "return": returnBuiltin,
		"exit": exitBuiltin, "set": setBuiltin, "export": exportBuiltin,
		"test": testBuiltin, "[": bracketBuiltin, "printf": printfBuiltin,
		"read": readBuiltin, "local": localBuiltin,
		".": sourceBuiltin("."), "source": sourceBuiltin("source"),
	}
}

// specialBuiltins are the POSIX special builtins AgentFS provides. Variable
// assignments before them persist in the shell.
var specialBuiltins = map[string]bool{
	":": true, "break": true, "continue": true, "return": true,
	"exit": true, "set": true, "export": true, ".": true,
}

// pipeBuiltins are the commands that a real shell runs itself rather than
// as a process, so a write of theirs to a finished pipeline reader ends the
// shell that runs them: the builtins of builtinCommands, and echo, pwd and cd.
var pipeBuiltins = map[string]bool{
	":": true, "break": true, "continue": true, "return": true, "exit": true, "set": true, "export": true,
	"test": true, "[": true, "printf": true, "read": true, "local": true, ".": true, "source": true,
	"echo": true, "pwd": true, "cd": true,
}

// exitBuiltin stops the script, or the pipeline element running it, with the
// given status or, without an operand, the status of the previous command.
func exitBuiltin(_ context.Context, c *Call) error {
	status := c.status
	switch len(c.Args) {
	case 0:
	case 1:
		n, err := strconv.ParseInt(c.Args[0], 10, 64)
		if err != nil {
			if err := writeText(c.Stderr, fmt.Sprintf("exit: numeric argument required: %q\n", c.Args[0])); err != nil {
				return err
			}
			return exitRequest{status: 2, builtin: true}
		}
		status = int(uint8(n))
	default:
		if err := writeText(c.Stderr, "exit: too many arguments\n"); err != nil {
			return err
		}
		return exitRequest{status: 1, builtin: true}
	}
	return exitRequest{status: status, builtin: true}
}

var shellOptions = map[string]byte{"errexit": 'e', "nounset": 'u', "pipefail": 'p'}

// setBuiltin supports the errexit, nounset and pipefail options. Any other use
// of set stops the script, as an error in a special builtin does in sh, so no
// later command runs without the options the script asked for.
func setBuiltin(_ context.Context, c *Call) error {
	if c.shell == nil {
		return fmt.Errorf("set is only available in a shell script")
	}
	changes := make(map[byte]bool)
	clearPositionals := false
	err := func() error {
		if len(c.Args) == 0 {
			return fmt.Errorf("listing variables is unsupported")
		}
		for i := 0; i < len(c.Args); i++ {
			arg := c.Args[i]
			if arg == "--" && i == len(c.Args)-1 {
				clearPositionals = true
				continue
			}
			if len(arg) < 2 || arg[0] != '-' && arg[0] != '+' || arg == "--" {
				return fmt.Errorf("setting positional parameters (%q) is unsupported", arg)
			}
			enable := arg[0] == '-'
			for _, letter := range []byte(arg[1:]) {
				switch letter {
				case 'e', 'u':
					changes[letter] = enable
				case 'o':
					if i+1 == len(c.Args) {
						return fmt.Errorf("listing options with %co is unsupported", arg[0])
					}
					i++
					option, ok := shellOptions[c.Args[i]]
					if !ok {
						return fmt.Errorf("option %q is unsupported", c.Args[i])
					}
					changes[option] = enable
				default:
					return fmt.Errorf("option %q is unsupported", string(arg[0])+string(letter))
				}
			}
		}
		return nil
	}()
	if err != nil {
		message := fmt.Sprintf("set: %v (supported form: %s); stopping the script\n", err, commandForms["set"])
		if err := writeText(c.Stderr, message); err != nil {
			return err
		}
		return exitRequest{status: 2}
	}
	for option, enable := range changes {
		switch option {
		case 'e':
			c.shell.errexit = enable
		case 'u':
			c.shell.nounset = enable
		case 'p':
			c.shell.pipefail = enable
		}
	}
	if clearPositionals {
		c.shell.positionals = nil
	}
	return nil
}

// Bash identifies commands in a function body as coming from the
// environment. Redirections on the function invocation belong to the caller.
func (c *Call) bashLocation() string {
	source := "bash"
	if c.shell != nil && c.shell.inFunction {
		source = "environment"
	}
	return fmt.Sprintf("%s: line %d", source, max(1, c.line))
}

func (c *Call) invalidIdentifier(command, arg string) error {
	return writeText(c.Stderr, fmt.Sprintf("%s: %s: `%s': not a valid identifier\n", c.bashLocation(), command, arg))
}

// exportBuiltin assigns variables. Every session variable is visible to the
// commands the shell runs, so export NAME only checks the name.
func exportBuiltin(_ context.Context, c *Call) error {
	args := c.Args
	for len(args) > 0 && args[0] == "-p" {
		args = args[1:]
	}
	if len(args) > 0 {
		if args[0] == "--" {
			args = args[1:]
		} else if strings.HasPrefix(args[0], "-") {
			return usageErrorf("unsupported option %q", args[0])
		}
	}
	if len(args) == 0 {
		var listing strings.Builder
		env := c.FS.State.Env
		for _, name := range slices.Sorted(maps.Keys(env)) {
			fmt.Fprintf(&listing, "export %s='%s'\n", name, strings.ReplaceAll(env[name], "'", `'\''`))
		}
		return writeText(c.Stdout, listing.String())
	}
	var status error
	for _, arg := range args {
		name, value, assigned := strings.Cut(arg, "=")
		if !validName(name) {
			if err := c.invalidIdentifier("export", arg); err != nil {
				return err
			}
			status = Exit(1)
			continue
		}
		if assigned {
			if c.FS.State.Env == nil {
				c.FS.State.Env = make(map[string]string)
			}
			c.FS.State.Env[name] = value
		}
	}
	return status
}
