package shell

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	shexpand "mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

type parameterExpansion struct {
	name    string
	length  bool
	op      syntax.ParExpOperator
	operand word
	slice   *syntax.Slice
	replace *parameterReplacement
}

type parameterReplacement struct {
	all         bool
	pattern     word
	replacement word
}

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
		size := len(value)
		if e.utf8Locale() {
			size = utf8.RuneCountInString(value)
		}
		return emitValue(strconv.Itoa(size))
	}
	if p.slice != nil || p.replace != nil || scalarPatternOperator(p.op) {
		if !set {
			if e.nounset {
				return unsetError{p.name}
			}
			return emitValue("")
		}
		// Bash skips pattern removal on empty strings before expanding the
		// pattern. Case conversion and substitution still expand their operands.
		if value == "" && scalarTrimOperator(p.op) {
			return emitValue("")
		}
		result, err := e.transformParameter(ctx, p, value)
		if err != nil {
			return err
		}
		return emitValue(result)
	}
	if !p.selectsOperand(value, set) {
		if p.op == syntax.AlternateUnset || p.op == syntax.AlternateUnsetOrNull {
			return emitValue("")
		}
		return emitValue(value)
	}
	switch p.op {
	case syntax.DefaultUnset, syntax.DefaultUnsetOrNull, syntax.AlternateUnset, syntax.AlternateUnsetOrNull:
		// Expand the chosen operand below, retaining its quotes.
	case syntax.AssignUnset, syntax.AssignUnsetOrNull:
		return e.assignParameter(ctx, p, quoted, emit)
	case syntax.ErrorUnset, syntax.ErrorUnsetOrNull:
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
	default:
		return fmt.Errorf("unsupported parameter operator %q", p.op)
	}
	if len(p.operand) == 0 {
		return emitValue("")
	}
	mode, positional := scalarField, false
	if split {
		mode, positional = e.positionalOperandMode(p.operand, quoted)
	}
	if mode == scalarField {
		return e.expandParts(ctx, p.operand, split, quoted, true, emit)
	}
	fields, emittedPositional, err := e.expandWordFields(ctx, p.operand, mode, emit)
	if err != nil {
		return err
	}
	positional = positional || emittedPositional || len(fields) > 1
	if len(fields) == 0 {
		// A selected $@ can trigger splitting in the enclosing operand
		// even when it has no arguments to contribute.
		if (quoted || mode == quotedAtOperandFields || mode == unquotedAtOperandFields) && positional {
			return emit(expandedPart{expanded: true, positional: true, quotedNull: quoted})
		}
		return nil
	}
	// An unquoted positional split can leave a null for the outer
	// word. Explicit quotes in a multi-field operand keep the last
	// field even when an adjacent expansion is empty.
	quotedNull := false
	if fields[len(fields)-1].value == "" {
		if len(fields) == 1 {
			quotedNull = mode == unquotedAtOperandFields || mode == nestedAtOperandFields
		} else if mode == unquotedAtOperandFields {
			quotedNull = !slices.ContainsFunc(p.operand, func(p piece) bool { return p.quoted })
		}
	}
	return emit(expandedPart{
		expanded: true, positional: positional, quoted: mode != operandFields, fields: fields,
		quotedNull: quotedNull,
	})
}

// selectsOperand reports whether Bash evaluates the word on the right
// of a parameter operator. Alternate operators reverse the usual test.
func (p *parameterExpansion) selectsOperand(value string, set bool) bool {
	switch p.op {
	case syntax.AlternateUnset:
		return set
	case syntax.AlternateUnsetOrNull:
		return set && value != ""
	case syntax.DefaultUnsetOrNull, syntax.AssignUnsetOrNull, syntax.ErrorUnsetOrNull:
		return !set || value == ""
	default:
		return !set
	}
}

// Bash handles these characters separately for tilde, process and array
// expansion. Literal occurrences in a double-quoted default or alternate
// operand can still separate fields when $@ triggers a split on IFS.
const operandPunctuation = ":=~<>["

// Bash joins an unquoted $@ default or alternate word after splitting
// the entire operand. A space in IFS separates the fields again, and
// explicitly quoted "$@" preserves the individual argument boundaries.
// The latter split must finish before any prefix or suffix outside the
// braces attaches to the first or last field.
func (e *expansion) positionalOperandMode(w word, quoted bool) (mode fieldMode, positional bool) {
	found, quotedAt, nested, mixed := false, false, false, false
	for _, p := range w {
		if p.quoted || p.variable && p.value == "@" && found {
			mixed = true
		}
		if (quoted || !p.quoted) && p.parameter != nil && len(p.parameter.operand) > 0 {
			nested = true
		}
		if p.variable && p.value == "@" {
			if p.quoted && !quoted {
				quotedAt = true
			} else {
				found = true
			}
		} else if quotedAt && !p.quoted && p.isExpansion() {
			positional = true
		}
	}
	if quotedAt {
		// A lone "$@" already carries its field boundaries. Keep mixed
		// quoted and unquoted arguments together for the enclosing split.
		if len(w) == 2 || found && len(e.positionals) != 0 {
			return scalarField, false
		}
		// A later unquoted expansion propagates positional splitting
		// even when "$@" itself emits no arguments.
		return quotedAtOperandFields, positional
	}
	if quoted {
		if found {
			return quotedOperandFields, true
		}
		if nested {
			return nestedQuotedOperandFields, false
		}
		return scalarField, false
	}
	ifs := e.ifs()
	if ifs != "" && !strings.Contains(ifs, " ") {
		if !found {
			found, _ = e.nestedPositionalOperand(w)
		}
	} else if found {
		// A lone $@ already carries its boundaries. With nested
		// operands, wait to see whether a selected one produces a
		// boundary before splitting the enclosing word.
		if len(w) == 1 || ifs == "" || ifs[0] == ' ' {
			return scalarField, false
		}
		if len(e.positionals) != 0 {
			if nested {
				return nestedAtOperandFields, false
			}
			if mixed {
				return scalarField, false
			}
		}
		// A non-space first separator protects the arguments. Split the
		// operand before attaching any text outside the braces.
		return unquotedAtOperandFields, true
	}
	if !found {
		if nested && len(w) > 1 && ifs != "" {
			return nestedAtOperandFields, false
		}
		return scalarField, false
	}
	return operandFields, true
}

// An unquoted operand joins its fields when it contains an unquoted $@.
// Look up variables without evaluating the operands. Stop at the first $@
// or before an assignment or pattern could affect later variable lookups.
func (e *expansion) nestedPositionalOperand(w word) (split, stop bool) {
	for _, part := range w {
		if part.variable && part.value == "@" {
			return !part.quoted, true
		}
		p := part.parameter
		if p == nil || p.length || p.slice != nil {
			continue
		}
		switch p.op {
		case syntax.DefaultUnset, syntax.DefaultUnsetOrNull, syntax.AlternateUnset, syntax.AlternateUnsetOrNull,
			syntax.AssignUnset, syntax.AssignUnsetOrNull:
			if !p.selectsOperand(e.lookupParameter(p.name)) {
				continue
			}
			split, stop := e.nestedPositionalOperand(p.operand)
			if stop || p.op == syntax.AssignUnset || p.op == syntax.AssignUnsetOrNull {
				return split && !part.quoted, true
			}
		default:
			return false, true
		}
	}
	return false, false
}

func (e *expansion) assignParameter(ctx context.Context, p *parameterExpansion, quoted bool, emit func(expandedPart) error) error {
	// Expand the operand once as a scalar assignment, including the distinct
	// separators for $@ and $*. Only quotes around the whole expansion
	// protect the assigned value from field splitting and globbing.
	var value strings.Builder
	positional, emptyQuotedAt := false, false
	if err := e.expandParts(ctx, p.operand, false, false, false, func(part expandedPart) error {
		if len(part.text) > maxExpansionBytes-value.Len() {
			return fmt.Errorf("shell expansion exceeds %d bytes", maxExpansionBytes)
		}
		value.WriteString(part.text)
		positional = positional || part.positional
		emptyQuotedAt = emptyQuotedAt || part.emptyQuotedAt
		return nil
	}); err != nil {
		return err
	}
	name, result := p.name, value.String()
	if err := emit(expandedPart{
		text: result, quoted: quoted, expanded: true, positional: positional,
		emptyQuotedAt: emptyQuotedAt, quotedNull: quoted && result == "",
	}); err != nil {
		return err
	}
	// A ${name:=word} expansion assigns in the current shell even while
	// building a temporary command environment. Keep any earlier prefix
	// in sync so later assignments and the command see the new value too.
	e.fs.State.Env[name] = result
	if _, pending := e.assigned[name]; pending {
		e.assigned[name] = result
	}
	return nil
}

// scalarPatternOperator identifies scalar transformations whose operands are
// shell patterns, even when the surrounding expansion is quoted.
func scalarPatternOperator(op syntax.ParExpOperator) bool {
	switch op {
	case syntax.UpperFirst, syntax.UpperAll, syntax.LowerFirst, syntax.LowerAll:
		return true
	default:
		return scalarTrimOperator(op)
	}
}

func scalarTrimOperator(op syntax.ParExpOperator) bool {
	switch op {
	case syntax.RemSmallPrefix, syntax.RemLargePrefix, syntax.RemSmallSuffix, syntax.RemLargeSuffix:
		return true
	default:
		return false
	}
}

// A preceding assignment in the same prefix may temporarily change the
// locale observed by a later parameter expansion.
func (e *expansion) utf8Locale() bool {
	if len(e.assigned) == 0 {
		return usesUTF8Locale(e.fs.State.Env)
	}
	env := make(map[string]string, 3)
	for _, key := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		env[key], _ = e.lookupParameter(key)
	}
	return usesUTF8Locale(env)
}

// transformParameter delegates scalar pattern operations to mvdan/sh. The
// existing expander evaluates all operands first, so the upstream expansion
// only sees scalar values and evaluated arithmetic. It has no callbacks for
// running commands, accessing files, or expanding user home directories.
func (e *expansion) transformParameter(ctx context.Context, p *parameterExpansion, value string) (string, error) {
	if len(value) > maxExpansionBytes {
		return "", fmt.Errorf("shell expansion exceeds %d bytes", maxExpansionBytes)
	}
	const input = "value"
	env := parameterOperands{input: value}
	param := &syntax.ParamExp{Param: &syntax.Lit{Value: input}}
	switch {
	case p.slice != nil:
		return e.parameterSlice(ctx, p.slice, value)
	case p.replace != nil:
		pattern, err := e.expandFields(ctx, p.replace.pattern, patternField)
		if err != nil {
			return "", err
		}
		replacement, err := e.fields(ctx, p.replace.replacement, false)
		if err != nil {
			return "", err
		}
		param.Repl = &syntax.Replace{
			All:  p.replace.all,
			Orig: env.bind("pattern", pattern[0].pattern),
			With: env.bind("replacement", replacement[0].value),
		}
	default:
		pattern, err := e.expandFields(ctx, p.operand, patternField)
		if err != nil {
			return "", err
		}
		param.Exp = &syntax.Expansion{Op: p.op, Word: env.bind("pattern", pattern[0].pattern)}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// The pattern engine counts runes even in the C locale. Encode
	// every operand consistently so literals and replacement text
	// survive a byte-oriented trim, substitution or case conversion.
	encoded := false
	if !e.utf8Locale() {
		for name, operand := range env {
			env[name] = patternBytes(operand)
			encoded = encoded || len(env[name]) != len(operand)
		}
	}
	result, err := shexpand.Literal(&shexpand.Config{Env: env}, &syntax.Word{Parts: []syntax.WordPart{param}})
	if err != nil {
		return "", err
	}
	if encoded {
		// ASCII and the private-use runes from patternBytes both
		// carry their original byte in the low eight bits.
		var raw strings.Builder
		raw.Grow(min(len(result), maxExpansionBytes))
		for _, r := range result {
			if raw.Len() == maxExpansionBytes {
				return "", fmt.Errorf("shell expansion exceeds %d bytes", maxExpansionBytes)
			}
			raw.WriteByte(byte(r))
		}
		result = raw.String()
	}
	return result, ctx.Err()
}

// Bash indexes bytes in the C locale and characters in a UTF-8 locale.
// Negative offsets and negative end positions are relative to the end.
func (e *expansion) parameterSlice(ctx context.Context, slice *syntax.Slice, value string) (string, error) {
	multibyte := e.utf8Locale()
	size := len(value)
	if multibyte {
		size = utf8.RuneCountInString(value)
	}
	start, end := 0, size
	if slice.Offset != nil {
		expr, err := e.expandArithmetic(ctx, slice.Offset)
		if err != nil {
			return "", err
		}
		start, _ = strconv.Atoi(expr) // expandArithmetic formats an int
		if start < 0 {
			start += size
		}
		if start < 0 || start > size {
			return "", nil
		}
	}
	if slice.Length != nil {
		expr, err := e.expandArithmetic(ctx, slice.Length)
		if err != nil {
			return "", err
		}
		length, _ := strconv.Atoi(expr)
		if length < 0 {
			end = size + length
			if end < start {
				return "", parameterFailure(expr + ": substring expression < 0")
			}
		} else {
			end = start + min(length, size-start)
		}
	}
	if multibyte {
		// Convert indices back to byte offsets to preserve invalid bytes.
		left, right := len(value), len(value)
		index := 0
		for i := range value {
			if index == start {
				left = i
			}
			if index == end {
				right = i
				break
			}
			index++
		}
		return value[left:right], ctx.Err()
	}
	return value[start:end], ctx.Err()
}

// parameterOperands binds expanded bytes as values instead of syntax literals;
// mvdan/sh never runs its own tilde or backslash expansion on these bytes.
type parameterOperands map[string]string

func (env parameterOperands) bind(name, value string) *syntax.Word {
	env[name] = value
	return &syntax.Word{Parts: []syntax.WordPart{&syntax.ParamExp{Short: true, Param: &syntax.Lit{Value: name}}}}
}

func (env parameterOperands) Get(name string) shexpand.Variable {
	value, set := env[name]
	if !set {
		return shexpand.Variable{}
	}
	return shexpand.Variable{Set: true, Kind: shexpand.String, Str: value}
}

func (parameterOperands) Each(func(string, shexpand.Variable) bool) {}
