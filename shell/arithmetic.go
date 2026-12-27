package shell

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	shexpand "mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

func (e *expansion) expandArithmetic(ctx context.Context, expr syntax.ArithmExpr) (string, error) {
	var budgetError error
	syntax.Walk(expr, func(node syntax.Node) bool {
		if node != nil && budgetError == nil {
			budgetError = e.expansionStep(ctx)
		}
		return budgetError == nil
	})
	if budgetError != nil {
		return "", budgetError
	}
	environment := arithmeticEnvironment{ctx: ctx, shell: e, setup: true}
	result, err := shexpand.Arithm(&shexpand.Config{Env: &environment}, expr)
	if environment.err != nil {
		return "", environment.err
	}
	if err != nil {
		return "", parameterFailure("arithmetic: " + err.Error())
	}
	return strconv.Itoa(result), ctx.Err()
}

// arithmeticEnvironment supplies only virtual-shell variables. Dynamic values
// become decimal literals; the evaluator never gets a string to reparse as
// shell syntax. The parser separately disallows arithmetic mutation and arrays.
type arithmeticEnvironment struct {
	ctx   context.Context
	shell *expansion
	setup bool
	err   error
}

func (e *arithmeticEnvironment) Get(name string) shexpand.Variable {
	if e.setup {
		// The pinned expander initializes field splitting with an IFS lookup
		// before reading arithmetic operands. Arithmetic does no splitting.
		e.setup = false
		if name == "IFS" {
			return shexpand.Variable{}
		}
	}
	if e.err == nil {
		e.err = e.ctx.Err()
	}
	if e.err != nil {
		return shexpand.Variable{Set: true, Kind: shexpand.String, Str: "0"}
	}
	value, err := e.shell.parameter(name)
	var number string
	if err == nil {
		number, err = decimalArithmetic(value)
		if err != nil {
			err = parameterFailure(fmt.Sprintf("arithmetic: %s requires an integer value", name))
		}
	}
	e.err = err
	return shexpand.Variable{Set: true, Kind: shexpand.String, Str: number}
}

func (*arithmeticEnvironment) Each(func(string, shexpand.Variable) bool) {}

// Convert a numeric operand to decimal without interpreting its contents
// as a shell expression. Both arithmetic expansion and [[ ]] accept empty
// values as zero and wrap integers at the width of Bash's intmax_t.
func decimalArithmetic(value string) (string, error) {
	if len(value) > maxExpansionBytes {
		return "", fmt.Errorf("arithmetic operand exceeds %d bytes", maxExpansionBytes)
	}
	text := strings.Trim(value, " \t\n")
	if text == "" {
		return "0", nil
	}
	// Unary signs are operators and may be separated from the number.
	negative := false
	for len(text) != 0 && (text[0] == '-' || text[0] == '+') {
		negative = negative != (text[0] == '-')
		text = strings.TrimLeft(text[1:], " \t\n")
	}
	token := text
	invalid := func(reason string) (string, error) {
		return "", fmt.Errorf("%s: %s (error token is %q)", value, reason, token)
	}
	if text == "" {
		token = strings.TrimLeft(value, " \t\n")
		return invalid("syntax error: operand expected")
	}
	base := 10
	if len(text) > 1 && text[0] == '0' {
		base = 8
		if text[1] == 'x' || text[1] == 'X' {
			base, text = 16, text[2:]
			if text == "" {
				return "0", nil
			}
		}
	} else if baseText, digits, custom := strings.Cut(text, "#"); custom {
		parsed, err := strconv.ParseUint(baseText, 10, 8)
		if err != nil || parsed < 2 || parsed > 64 {
			return invalid("invalid arithmetic base")
		}
		base, text = int(parsed), digits
	}
	if text == "" {
		return invalid("invalid integer constant")
	}
	const digits = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ@_"
	var number uint64
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c == '#' {
			return invalid("invalid number")
		}
		if base <= 36 && 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		digit := strings.IndexByte(digits, c)
		if digit < 0 || digit >= base {
			return invalid("value too great for base")
		}
		number = number*uint64(base) + uint64(digit)
	}
	if negative {
		number = -number
	}
	return strconv.FormatInt(int64(number), 10), nil
}
