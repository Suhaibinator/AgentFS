package shell

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// extendedTest stores validated operands so an unsupported construct in a
// short-circuited branch still fails before execution starts.
type extendedTest struct {
	operator    string
	left, right *extendedTest
	word        word
}

func (p *astAdapter) extendedTest(node syntax.TestExpr, depth int) (*extendedTest, error) {
	if err := p.take(node.Pos(), depth); err != nil {
		return nil, err
	}
	switch node := node.(type) {
	case *syntax.ParenTest:
		return p.extendedTest(node.X, depth+1)
	case *syntax.Word:
		// [[ ]] expands operands without brace expansion, field splitting
		// or filename expansion. In particular, braces in an ERE are part
		// of the pattern.
		parts, err := p.wordParts(node.Parts, depth, unquotedLiteral)
		if err != nil {
			return nil, err
		}
		w, err := markTildes(parts, false, int(node.Pos().Offset()))
		if err != nil {
			return nil, err
		}
		return &extendedTest{word: w}, nil
	case *syntax.UnaryTest:
		op := node.Op.String()
		if op != "!" && !unaryTestOperator(op) {
			return nil, unsupportedExtendedTestOperator(op, node.OpPos)
		}
		if _, ok := node.X.(*syntax.Word); op != "!" && !ok {
			return nil, fmt.Errorf("expected a word after [[ ]] test operator %q at byte %d", op, node.OpPos.Offset()+1)
		}
		left, err := p.extendedTest(node.X, depth+1)
		if err != nil {
			return nil, err
		}
		return &extendedTest{operator: op, left: left}, nil
	case *syntax.BinaryTest:
		op := node.Op.String()
		switch op {
		case "&&", "||", "=", "==", "!=", "=~", "<", ">":
		default:
			if !integerTestOperator(op) {
				return nil, unsupportedExtendedTestOperator(op, node.OpPos)
			}
		}
		if op != "&&" && op != "||" {
			_, leftWord := node.X.(*syntax.Word)
			_, rightWord := node.Y.(*syntax.Word)
			if !leftWord || !rightWord {
				return nil, fmt.Errorf("expected words around [[ ]] test operator %q at byte %d", op, node.OpPos.Offset()+1)
			}
		}
		left, err := p.extendedTest(node.X, depth+1)
		if err != nil {
			return nil, err
		}
		right, err := p.extendedTest(node.Y, depth+1)
		if err != nil {
			return nil, err
		}
		return &extendedTest{operator: op, left: left, right: right}, nil
	default:
		return nil, fmt.Errorf("unsupported [[ ]] test syntax at byte %d", node.Pos().Offset()+1)
	}
}

func unsupportedExtendedTestOperator(operator string, pos syntax.Pos) error {
	return fmt.Errorf("unsupported [[ ]] test operator %q at byte %d", operator, pos.Offset()+1)
}

func runExtendedTest(ctx context.Context, call *Call, expand *expansion, test *extendedTest) (int, error) {
	status, err := expand.evaluateTest(ctx, test, call)
	if err != nil {
		return expansionFailure(call, err)
	}
	return status, nil
}

func extendedTestStatus(matched bool) int {
	if matched {
		return 0
	}
	return 1
}

func (e *expansion) evaluateTest(ctx context.Context, test *extendedTest, call *Call) (int, error) {
	if err := e.expansionStep(ctx); err != nil {
		return 1, err
	}
	switch test.operator {
	case "":
		value, err := e.testOperand(ctx, test.word)
		return extendedTestStatus(value != ""), err
	case "!":
		status, err := e.evaluateTest(ctx, test.left, call)
		return extendedTestStatus(status != 0), err
	case "&&", "||":
		status, err := e.evaluateTest(ctx, test.left, call)
		if err != nil || (status == 0) == (test.operator == "||") {
			return status, err
		}
		return e.evaluateTest(ctx, test.right, call)
	}
	left, err := e.testOperand(ctx, test.left.word)
	if err != nil {
		return 1, err
	}
	if test.right == nil {
		matched, err := testUnary(ctx, e.fs, test.operator, left)
		return extendedTestStatus(matched), err
	}
	switch test.operator {
	case "=", "==", "!=":
		matched, err := e.caseMatch(ctx, test.right.word, left)
		return extendedTestStatus(matched == (test.operator != "!=")), err
	case "=~":
		return e.matchTestRegexp(ctx, test.right.word, left)
	default:
		right, err := e.testOperand(ctx, test.right.word)
		if err != nil {
			return 1, err
		}
		if integerTestOperator(test.operator) {
			// Only [[ ]] treats these operands as shell arithmetic.
			// The ordinary test and [ builtins always use decimal.
			for _, operand := range []*string{&left, &right} {
				if name := strings.TrimSpace(*operand); validName(name) {
					if *operand, err = e.parameter(name); err != nil {
						return 1, err
					}
				}
				if *operand, err = decimalArithmetic(*operand); err != nil {
					_, writeErr := fmt.Fprintf(call.Stderr, "bash: line %d: [[: %v\n", max(1, call.line), err)
					return 1, writeErr
				}
			}
		}
		matched, _, err := testBinary(left, test.operator, right)
		if err != nil {
			_, writeErr := fmt.Fprintf(call.Stderr, "[[: %v\n", err)
			return 2, writeErr
		}
		return extendedTestStatus(matched), nil
	}
}

func (e *expansion) testOperand(ctx context.Context, w word) (string, error) {
	fields, err := e.fields(ctx, w, false)
	if err != nil {
		return "", err
	}
	return fields[0].value, nil
}

func (e *expansion) matchTestRegexp(ctx context.Context, w word, subject string) (int, error) {
	var pattern strings.Builder
	err := e.expandParts(ctx, w, false, false, false, func(part expandedPart) error {
		e.bytes += len(part.text) + 1
		if e.bytes > maxExpansionBytes {
			return fmt.Errorf("shell expansion exceeds %d bytes", maxExpansionBytes)
		}
		value := part.text
		if part.quoted {
			value = regexp.QuoteMeta(value)
		}
		pattern.WriteString(value)
		return nil
	})
	if err != nil {
		return 1, err
	}
	utf8Locale := usesUTF8Locale(e.fs.State.Env)
	translated, err := translatePOSIX(pattern.String(), posixDialect{
		extended: true, byteMode: !utf8Locale, unicodeClasses: utf8Locale, shellBracketEscapes: true,
	})
	if err != nil {
		return 2, nil
	}
	// Bash ERE matching does not use REG_NEWLINE.
	matcher, err := compilePOSIXLineRegexp("(?s)"+translated, utf8Locale)
	if err != nil {
		return 2, nil
	}
	return extendedTestStatus(matcher.MatchString(subject)), ctx.Err()
}
