package shell

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"strconv"
	"strings"
	"time"
)

// Each invocation has its own cause, including nested timeout commands.
type commandTimeout struct{ duration time.Duration }

func (t *commandTimeout) Error() string { return fmt.Sprintf("command timed out after %s", t.duration) }
func (*commandTimeout) Unwrap() error   { return context.DeadlineExceeded }

func isContextInterruption(err error) bool {
	return !isLimitError(err) && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled))
}

func timeoutCommand(parent context.Context, c *Call) error {
	if c.shell == nil {
		return errors.New("timeout requires a running shell")
	}
	args := c.Args
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) < 2 {
		return timeoutUsage(c, "expected "+commandForms["timeout"])
	}
	duration, valid := timeoutDuration(args[0])
	if !valid {
		return timeoutUsage(c, fmt.Sprintf("invalid duration or option %q", args[0]))
	}

	ctx := parent
	var expiry *commandTimeout
	if duration > 0 {
		expiry = &commandTimeout{duration}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(parent, duration, expiry)
		defer cancel()
		// Pipe I/O has no context parameter. The scheduler lends this
		// stage to the timed utility until it returns.
		if st := c.shell.budget.running; st != nil {
			previous := st.ctx
			st.ctx = ctx
			defer func() { st.ctx = previous }()
		}
	}
	status, err := timeoutTarget(ctx, c, args[1:])
	if parent.Err() != nil {
		return parent.Err()
	}
	if expiry != nil && context.Cause(ctx) == expiry && (err == nil || isContextInterruption(err)) {
		return Exit(124)
	}
	if err != nil {
		return err
	}
	return Exit(status)
}

func timeoutTarget(ctx context.Context, c *Call, args []string) (int, error) {
	name := args[0]
	// Some shell builtins (e.g. printf and test) also exist as utilities.
	// The shell-only names have no executable counterpart in AgentFS.
	switch name {
	case "cd", "help", "local", "read", "source":
	default:
		if !specialBuiltins[name] && c.shell.engine.Commands[name] != nil {
			return c.invokeUtility(ctx, args)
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
	_, err := fmt.Fprintln(c.Stderr, "timeout:", message)
	return status, err
}

func timeoutUsage(c *Call, message string) error {
	if _, err := fmt.Fprintln(c.Stderr, "timeout:", message); err != nil {
		return err
	}
	return Exit(125)
}

func timeoutDuration(s string) (time.Duration, bool) {
	whole, rest := decimalDigits(strings.TrimPrefix(s, "+"))
	var fraction string
	if after, ok := strings.CutPrefix(rest, "."); ok {
		fraction, rest = decimalDigits(after)
	}
	if whole == "" && fraction == "" {
		return 0, false
	}
	var unit time.Duration
	switch rest {
	case "", "s":
		unit = time.Second
	case "m":
		unit = time.Minute
	case "h":
		unit = time.Hour
	case "d":
		unit = 24 * time.Hour
	default:
		return 0, false
	}
	// Convert the fractional digits from right to left, rounding up to
	// the next nanosecond so only a literal zero disables the timer.
	var nanos time.Duration
	for i := len(fraction) - 1; i >= 0; i-- {
		nanos = (time.Duration(fraction[i]-'0')*unit + nanos + 9) / 10
	}
	if whole == "" {
		return nanos, true
	}
	value, err := strconv.ParseUint(whole, 10, 64)
	if err != nil || value > uint64((math.MaxInt64-nanos)/unit) {
		// The enclosing script always has a representable, earlier limit.
		return math.MaxInt64, true
	}
	return time.Duration(value)*unit + nanos, true
}
