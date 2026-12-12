package shell

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"math/big"
	"strings"
	"time"

	"github.com/Suhaibinator/AgentFS/internal/ratelimit"
)

// Each invocation has its own cause, including nested timeout commands.
type commandTimeout struct{ duration time.Duration }

func (t *commandTimeout) Error() string { return fmt.Sprintf("command timed out after %s", t.duration) }
func (*commandTimeout) Unwrap() error   { return context.DeadlineExceeded }

func isContextInterruption(err error) bool {
	return !isLimitError(err) && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled))
}

// A command timeout interrupts this use of a shared writer. Return the
// specific cause so checkedWriter leaves the stream usable for recovery.
func commandExpiry(ctx context.Context) error {
	if ctx.Err() != nil {
		if expiry, ok := context.Cause(ctx).(*commandTimeout); ok {
			return expiry
		}
	}
	return nil
}

func timeoutCommand(parent context.Context, c *Call) error {
	if c.shell == nil {
		return errors.New("timeout requires a running shell")
	}
	args := c.Args
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	} else if len(args) > 0 && len(args[0]) > 1 && args[0][0] == '-' {
		// As for GNU timeout, a duration that begins with - follows --.
		return timeoutUsage(c, fmt.Sprintf("unsupported option %q", args[0]))
	}
	if len(args) < 2 {
		return timeoutUsage(c, "expected "+commandForms["timeout"])
	}
	duration, valid := timeoutDuration(args[0])
	if !valid {
		return timeoutUsage(c, fmt.Sprintf("invalid duration %q", args[0]))
	}

	ctx := parent
	var expiry *commandTimeout
	if duration > 0 {
		expiry = &commandTimeout{duration}
		var cancel context.CancelFunc
		ctx, cancel = ratelimit.WithCommandTimeout(parent, duration, expiry)
		defer cancel()
		// Writers can be shared across commands and pipeline stages.
		// Bind I/O to the timed utility only while it has control.
		budget := c.shell.budget
		active := &budget.ctx
		if st := budget.running; st != nil {
			active = &st.ctx
		}
		previous := *active
		*active = ctx
		defer func() { *active = previous }()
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

// timeoutDuration reads DURATION as GNU timeout does with strtod: leading
// white space, a sign, then a decimal or hexadecimal floating-point number or
// "inf" or "infinity" in any case, and at most one suffix of s, m, h or d.
// Negative values other than -0 are invalid, as is NaN. The value is exact
// and rounded up to the next nanosecond, so only zero disables the timer.
// Larger values than a time.Duration holds, infinity included, become its
// maximum: the enclosing script always has an earlier limit.
func timeoutDuration(s string) (time.Duration, bool) {
	s = strings.TrimLeft(s, " \t\n\v\f\r")
	negative := strings.HasPrefix(s, "-")
	if negative || strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	n, rest, ok := scanFloat(s)
	if !ok {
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
	switch {
	case n.mantissa == nil:
		return math.MaxInt64, !negative
	case n.mantissa.Sign() == 0:
		return 0, true
	case negative:
		return 0, false
	}
	return n.nanoseconds(unit), true
}

// strtodNumber is mantissa × radix^exponent, or infinity when mantissa is
// nil.
type strtodNumber struct {
	mantissa *big.Int
	radix    int64
	exponent int
}

// scanFloat reads the longest prefix of s that strtod converts, without a
// sign. NaN is left unread, since no duration accepts it.
func scanFloat(s string) (strtodNumber, string, bool) {
	for _, name := range []string{"infinity", "inf"} {
		if len(s) >= len(name) && strings.EqualFold(s[:len(name)], name) {
			return strtodNumber{}, s[len(name):], true
		}
	}
	if len(s) > 1 && s[0] == '0' && s[1]|0x20 == 'x' {
		// Without a hexadecimal digit, strtod reads just the 0.
		if digits, scale, rest := scanMantissa(s[2:], 16); digits != "" {
			exponent, rest := scanExponent(rest, 'p')
			return strtodNumber{parseMantissa(digits, 16), 2, exponent - 4*scale}, rest, true
		}
	}
	digits, scale, rest := scanMantissa(s, 10)
	if digits == "" {
		return strtodNumber{}, s, false
	}
	exponent, rest := scanExponent(rest, 'e')
	return strtodNumber{parseMantissa(digits, 10), 10, exponent - scale}, rest, true
}

// scanMantissa returns the digits of s before and after an optional point,
// and how many follow the point.
func scanMantissa(s string, base int) (digits string, scale int, rest string) {
	isDigit := func(c byte) bool {
		lower := c | 0x20
		return '0' <= c && c <= '9' || base == 16 && 'a' <= lower && lower <= 'f'
	}
	end := 0
	for end < len(s) && isDigit(s[end]) {
		end++
	}
	digits = s[:end]
	if end < len(s) && s[end] == '.' {
		start := end + 1
		for end = start; end < len(s) && isDigit(s[end]); end++ {
		}
		digits += s[start:end]
		scale = end - start
	}
	if digits == "" {
		return "", 0, s
	}
	return digits, scale, s[end:]
}

// scanExponent reads an exponent introduced by marker, when one follows.
// It saturates far beyond any exponent that changes the result.
func scanExponent(s string, marker byte) (int, string) {
	if s == "" || s[0]|0x20 != marker {
		return 0, s
	}
	i, sign := 1, 1
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		if s[i] == '-' {
			sign = -1
		}
		i++
	}
	start, exponent := i, 0
	for ; i < len(s) && '0' <= s[i] && s[i] <= '9'; i++ {
		exponent = min(exponent*10+int(s[i]-'0'), 1<<30)
	}
	if i == start {
		return 0, s
	}
	return sign * exponent, s[i:]
}

func parseMantissa(digits string, base int) *big.Int {
	n, _ := new(big.Int).SetString(digits, base)
	return n
}

// nanoseconds converts a positive value in units of unit, rounding up.
func (n strtodNumber) nanoseconds(unit time.Duration) time.Duration {
	value := new(big.Int).Mul(n.mantissa, big.NewInt(int64(unit)))
	radix := big.NewInt(n.radix)
	if n.exponent >= 0 {
		// The value is at least one second times 2^exponent.
		if n.exponent >= 64 {
			return math.MaxInt64
		}
		value.Mul(value, radix.Exp(radix, big.NewInt(int64(n.exponent)), nil))
	} else {
		// A divisor of at least 2^-exponent leaves less than a nanosecond.
		if -n.exponent > value.BitLen() {
			return 1
		}
		var remainder big.Int
		value.QuoRem(value, radix.Exp(radix, big.NewInt(int64(-n.exponent)), nil), &remainder)
		if remainder.Sign() != 0 {
			value.Add(value, big.NewInt(1))
		}
	}
	if !value.IsInt64() {
		return math.MaxInt64
	}
	return time.Duration(value.Int64())
}
