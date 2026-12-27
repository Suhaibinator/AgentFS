package shell

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"

	"github.com/Suhaibinator/AgentFS/vfs"
)

func testBuiltin(ctx context.Context, c *Call) error {
	return runTest(ctx, c, "test", c.Args)
}

func bracketBuiltin(ctx context.Context, c *Call) error {
	if len(c.Args) == 0 || c.Args[len(c.Args)-1] != "]" {
		return testDiagnostic(c, "[", fmt.Errorf("missing closing ]"))
	}
	return runTest(ctx, c, "[", c.Args[:len(c.Args)-1])
}

func runTest(ctx context.Context, c *Call, name string, args []string) error {
	matched, err := testExpression(ctx, c.FS, args)
	if err != nil {
		if ctx.Err() != nil || isLimitError(err) {
			return err
		}
		return testDiagnostic(c, name, err)
	}
	if !matched {
		return Exit(1)
	}
	return nil
}

func testDiagnostic(c *Call, name string, err error) error {
	if _, writeErr := fmt.Fprintf(c.Stderr, "%s: %v\n", name, err); writeErr != nil {
		return writeErr
	}
	return Exit(2)
}

// test examines its argument count before interpreting operators. A single
// operand always tests its length, and a three-argument binary comparison
// takes precedence over negation or grouping.
func testExpression(ctx context.Context, workspace *vfs.FS, args []string) (bool, error) {
	switch len(args) {
	case 0:
		return false, nil
	case 1:
		return args[0] != "", nil
	case 3:
		if matched, binary, err := testBinary(args[0], args[1], args[2]); binary {
			return matched, err
		}
	}
	if args[0] == "!" && len(args) <= 4 {
		matched, err := testExpression(ctx, workspace, args[1:])
		return !matched, err
	}
	if len(args) == 2 {
		return testUnary(ctx, workspace, args[0], args[1])
	}
	if len(args) <= 4 && args[0] == "(" && args[len(args)-1] == ")" {
		return testExpression(ctx, workspace, args[1:len(args)-1])
	}
	if len(args) == 3 {
		return false, fmt.Errorf("unsupported binary operator %q", args[1])
	}
	return false, fmt.Errorf("expected a single test expression. Combine tests with && or ||")
}

func testBinary(left, operator, right string) (matched, recognized bool, err error) {
	switch operator {
	case "=", "==":
		return left == right, true, nil
	case "!=":
		return left != right, true, nil
	case "<":
		return left < right, true, nil
	case ">":
		return left > right, true, nil
	default:
		if !integerTestOperator(operator) {
			return false, false, nil
		}
	}
	a, err := testInteger(left)
	if err != nil {
		return false, true, err
	}
	b, err := testInteger(right)
	if err != nil {
		return false, true, err
	}
	switch operator {
	case "-eq":
		matched = a == b
	case "-ne":
		matched = a != b
	case "-lt":
		matched = a < b
	case "-le":
		matched = a <= b
	case "-gt":
		matched = a > b
	case "-ge":
		matched = a >= b
	}
	return matched, true, nil
}

func integerTestOperator(operator string) bool {
	switch operator {
	case "-eq", "-ne", "-lt", "-le", "-gt", "-ge":
		return true
	default:
		return false
	}
}

func testInteger(value string) (int64, error) {
	number, err := strconv.ParseInt(strings.Trim(value, " \t\n\r\v\f"), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("expected an integer, got %q", value)
	}
	return number, nil
}

func unaryTestOperator(operator string) bool {
	switch operator {
	case "-n", "-z", "-e", "-f", "-d", "-h", "-L", "-r", "-w", "-x", "-s", "-c":
		return true
	default:
		return false
	}
}

func testUnary(ctx context.Context, workspace *vfs.FS, operator, value string) (bool, error) {
	switch operator {
	case "-n":
		return value != "", nil
	case "-z":
		return value == "", nil
	}
	if !unaryTestOperator(operator) {
		return false, fmt.Errorf("unsupported unary operator %q", operator)
	}
	entry, err := workspace.Stat(ctx, value)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrInvalid) {
			return false, nil
		}
		return false, err
	}
	mode := entry.Mode
	if operator == "-e" {
		return true, nil
	}
	if operator == "-h" || operator == "-L" {
		return mode.Type() == fs.ModeSymlink, nil
	}
	// A symbolic link is an entry in the VFS. Its target is never resolved.
	if mode.Type() == fs.ModeSymlink {
		return false, nil
	}
	switch operator {
	case "-f":
		return mode.IsRegular(), nil
	case "-d":
		return mode.IsDir(), nil
	case "-r":
		return mode.Perm()&0444 != 0, nil
	case "-w":
		return mode.Perm()&0222 != 0, nil
	case "-x":
		return mode.Perm()&0111 != 0, nil
	case "-c":
		return mode&fs.ModeCharDevice != 0, nil
	case "-s":
		if mode.IsDir() {
			return true, nil // directories have a nonzero size, as in find -size
		}
		if mode.IsRegular() {
			data, err := workspace.ReadFile(ctx, value)
			return len(data) != 0, err
		}
	}
	return false, nil
}
