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
		var ok bool
		number, ok = decimalArithmetic(value)
		if !ok {
			err = parameterFailure(fmt.Sprintf("arithmetic: %s requires an integer value", name))
		}
	}
	e.err = err
	return shexpand.Variable{Set: true, Kind: shexpand.String, Str: number}
}

func (*arithmeticEnvironment) Each(func(string, shexpand.Variable) bool) {}

func decimalArithmetic(text string) (string, bool) {
	if len(text) > maxExpansionBytes {
		return "", false
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "0", true
	}
	negative := text[0] == '-'
	if negative || text[0] == '+' {
		text = text[1:]
	}
	base := 10
	if baseText, digits, custom := strings.Cut(text, "#"); custom {
		parsed, err := strconv.ParseUint(baseText, 10, 8)
		if err != nil || parsed < 2 || parsed > 64 {
			return "", false
		}
		base, text = int(parsed), digits
	} else if len(text) > 1 && text[0] == '0' {
		base = 8
		if text[1] == 'x' || text[1] == 'X' {
			base, text = 16, text[2:]
		}
	}
	if text == "" {
		return "", false
	}
	const digits = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ@_"
	var value uint64
	for i := 0; i < len(text); i++ {
		c := text[i]
		if base <= 36 && 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		digit := strings.IndexByte(digits, c)
		if digit < 0 || digit >= base {
			return "", false
		}
		value = value*uint64(base) + uint64(digit)
	}
	if negative {
		value = -value
	}
	return strconv.FormatInt(int64(value), 10), true
}
