package shell

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"mvdan.cc/sh/v3/pattern"
	"mvdan.cc/sh/v3/syntax"
)

// parameterFailure terminates a noninteractive shell after an expansion
// reports an explicitly required value or an invalid arithmetic operation.
type parameterFailure string

func (e parameterFailure) Error() string { return string(e) }

func (e *expansion) expansionStep(ctx context.Context) error {
	if e.step != nil {
		return e.step(ctx)
	}
	return ctx.Err()
}

func (e *expansion) expandParameter(ctx context.Context, p *parameterExpansion, split, quoted bool, emit func(expandedPart) error) error {
	if err := e.expansionStep(ctx); err != nil {
		return err
	}
	value, set := e.lookupParameter(p.name)
	emitValue := func(text string) error {
		return emit(expandedPart{text: text, quoted: quoted, expanded: true})
	}
	if p.length {
		if !set && e.nounset {
			return unsetError{p.name}
		}
		return emitValue(strconv.Itoa(utf8.RuneCountInString(value)))
	}
	missing := !set
	switch p.op {
	case syntax.DefaultUnsetOrNull, syntax.AlternateUnsetOrNull, syntax.AssignUnsetOrNull, syntax.ErrorUnsetOrNull:
		missing = missing || value == ""
	}
	switch p.op {
	case syntax.AlternateUnset, syntax.AlternateUnsetOrNull:
		if missing {
			return emitValue("")
		}
	case syntax.DefaultUnset, syntax.DefaultUnsetOrNull:
		if !missing {
			return emitValue(value)
		}
	case syntax.AssignUnset, syntax.AssignUnsetOrNull:
		if !missing {
			return emitValue(value)
		}
		return e.assignParameter(ctx, p, split, quoted, emit)
	case syntax.ErrorUnset, syntax.ErrorUnsetOrNull:
		if !missing {
			return emitValue(value)
		}
		fields, err := e.fields(ctx, p.operand, false)
		if err != nil {
			return err
		}
		diagnostic := fields[0].value
		if len(p.operand) == 0 {
			diagnostic = "parameter is unset"
			if p.op == syntax.ErrorUnsetOrNull {
				diagnostic = "parameter is unset or empty"
			}
		}
		return parameterFailure(p.name + ": " + diagnostic)
	case syntax.RemSmallPrefix, syntax.RemLargePrefix, syntax.RemSmallSuffix, syntax.RemLargeSuffix:
		if !set && e.nounset {
			return unsetError{p.name}
		}
		trimmed, err := e.trimParameter(ctx, p, value)
		if err != nil {
			return err
		}
		return emitValue(trimmed)
	default:
		return fmt.Errorf("unsupported parameter operator %q", p.op)
	}
	if len(p.operand) == 0 {
		return emitValue("")
	}
	return e.expandParts(ctx, p.operand, split, quoted, true, emit)
}

func (e *expansion) assignParameter(ctx context.Context, p *parameterExpansion, split, quoted bool, emit func(expandedPart) error) error {
	// Capture the scalar value and keep each part's quoting in the result.
	// Expanding twice could duplicate command substitution side effects.
	var value strings.Builder
	if err := e.expandParts(ctx, p.operand, split, quoted, true, func(part expandedPart) error {
		if part.startsArgument {
			value.WriteString(e.ifsSeparator())
		}
		if len(part.text) > maxExpansionBytes-value.Len() {
			return fmt.Errorf("shell expansion exceeds %d bytes", maxExpansionBytes)
		}
		value.WriteString(part.text)
		return emit(part)
	}); err != nil {
		return err
	}
	name, result := p.name, value.String()
	if _, pending := e.assigned[name]; pending {
		e.assigned[name] = result
	} else {
		e.fs.State.Env[name] = result
	}
	if len(p.operand) == 0 {
		return emit(expandedPart{quoted: quoted, expanded: true})
	}
	return nil
}

func (e *expansion) trimParameter(ctx context.Context, p *parameterExpansion, value string) (string, error) {
	fields, err := e.expandFields(ctx, p.operand, false, true)
	if err != nil {
		return "", err
	}
	if len(value) > maxExpansionBytes {
		return "", fmt.Errorf("shell expansion exceeds %d bytes", maxExpansionBytes)
	}
	var mode pattern.Mode
	if p.op == syntax.RemSmallPrefix || p.op == syntax.RemSmallSuffix {
		mode = pattern.Shortest
	}
	expression, err := pattern.Regexp(fields[0].pattern, mode)
	if err != nil {
		return value, ctx.Err()
	}
	capture := "(" + expression + ")"
	switch p.op {
	case syntax.RemSmallSuffix:
		capture = `\A(?s:.*)` + capture + `\z`
	case syntax.RemLargeSuffix:
		capture += `\z`
	default:
		capture = `\A` + capture
	}
	matcher, err := regexp.Compile(capture)
	if err != nil {
		return value, ctx.Err()
	}
	if match := matcher.FindReaderSubmatchIndex(caseSubject{ctx, strings.NewReader(value)}); match != nil {
		value = value[:match[2]] + value[match[3]:]
	}
	return value, ctx.Err()
}
