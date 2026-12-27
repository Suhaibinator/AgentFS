package shell

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"mvdan.cc/sh/v3/syntax"
)

type wordMode uint8

const (
	ordinaryWord wordMode = iota
	assignmentWord
	casePatternWord
	literalDelimiterWord
	hereDocWord
	literalHereDocWord
	hereDocTabsWord
	literalHereDocTabsWord
)

type literalMode uint8

const (
	unquotedLiteral literalMode = iota
	doubleQuotedLiteral
	hereDocLiteral
	rawLiteral
)

func (p *astAdapter) word(w *syntax.Word, depth int, mode wordMode) (word, error) {
	if w == nil || len(w.Parts) == 0 {
		return word{{}}, nil
	}
	var quotes literalMode
	switch mode {
	case ordinaryWord, casePatternWord:
		// SplitBraces, unlike parsing alone, detects Bash brace expansion.
		// Keep the original AST for all of its source positions.
		check := *w
		if syntax.SplitBraces(&check) {
			return nil, braceExpansionError(int(w.Pos().Offset()))
		}
	case hereDocWord, hereDocTabsWord:
		quotes = hereDocLiteral
	case literalHereDocWord, literalHereDocTabsWord:
		quotes = rawLiteral
	}
	result, err := p.wordParts(w.Parts, depth, quotes)
	if err != nil {
		return nil, err
	}
	switch mode {
	case ordinaryWord, assignmentWord, casePatternWord:
		return markTildes(result, mode == assignmentWord, int(w.Pos().Offset()))
	case hereDocTabsWord, literalHereDocTabsWord:
		trimHereTabs(result)
	}
	return result, nil
}

func (p *astAdapter) wordParts(parts []syntax.WordPart, depth int, mode literalMode) (word, error) {
	var result word
	for _, part := range parts {
		if err := p.take(part.Pos(), depth); err != nil {
			return nil, err
		}
		switch n := part.(type) {
		case *syntax.Lit:
			result = appendLiteral(result, p.restoreCR(n.Value), mode)
		case *syntax.SglQuoted:
			if n.Dollar {
				return nil, dollarQuoteError(n.Pos())
			}
			result = append(result, piece{value: p.restoreCR(n.Value), quoted: true})
		case *syntax.DblQuoted:
			if n.Dollar {
				return nil, dollarQuoteError(n.Pos())
			}
			quoted, err := p.wordParts(n.Parts, depth, doubleQuotedLiteral)
			if err != nil {
				return nil, err
			}
			result = append(result, piece{quoted: true})
			result = append(result, quoted...)
		case *syntax.ParamExp:
			param, err := p.parameter(n, depth, mode)
			if err != nil {
				return nil, err
			}
			result = append(result, param)
		case *syntax.CmdSubst:
			if n.Backquotes {
				return nil, commandSubstitutionError(int(n.Pos().Offset()))
			}
			if !p.extended || n.TempFile || n.ReplyVar {
				return nil, fmt.Errorf("command substitution is unsupported at byte %d. Use a pipeline or write output to a file", n.Pos().Offset()+1)
			}
			body, err := p.list(n.Stmts, depth+1)
			if err != nil {
				return nil, err
			}
			result = append(result, piece{substitution: &commandSubstitution{body: body}, quoted: mode != unquotedLiteral})
		case *syntax.ArithmExp:
			if !p.extended || n.Bracket || n.Unsigned {
				return nil, arithmeticError(int(n.Pos().Offset()))
			}
			if err := p.validateArithmetic(n.X, depth+1, false); err != nil {
				return nil, err
			}
			result = append(result, piece{arithmetic: n.X, quoted: mode != unquotedLiteral})
		case *syntax.ProcSubst:
			return nil, fmt.Errorf("process substitution is unsupported at byte %d. Use a pipeline or redirect through a workspace file", n.Pos().Offset()+1)
		case *syntax.BraceExp:
			return nil, braceExpansionError(int(n.Pos().Offset()))
		default:
			return nil, fmt.Errorf("unsupported shell word syntax at byte %d", part.Pos().Offset()+1)
		}
	}
	return result, nil
}

func appendLiteral(result word, literal string, mode literalMode) word {
	if mode == rawLiteral {
		return append(result, piece{value: literal, quoted: true})
	}
	quoted := mode != unquotedLiteral
	escapable := ""
	switch mode {
	case doubleQuotedLiteral:
		escapable = "$`\"\\\n"
	case hereDocLiteral:
		escapable = "$`\\\n"
	}
	start := 0
	for i := 0; i+1 < len(literal); i++ {
		if literal[i] != '\\' || quoted && !strings.ContainsRune(escapable, rune(literal[i+1])) {
			continue
		}
		if i > start {
			result = append(result, piece{value: literal[start:i], quoted: quoted})
		}
		_, width := utf8.DecodeRuneInString(literal[i+1:])
		start = i + 1 + width
		if literal[i+1] != '\n' {
			result = append(result, piece{value: literal[i+1 : start], quoted: true})
		}
		i = start - 1
	}
	if start < len(literal) || len(literal) == 0 {
		result = append(result, piece{value: literal[start:], quoted: quoted})
	}
	return result
}

func trimHereTabs(w word) {
	lineStart := true
	for i, part := range w {
		if part.variable || part.substitution != nil || part.parameter != nil || part.arithmetic != nil {
			lineStart = false
			continue
		}
		var trimmed strings.Builder
		for j := 0; j < len(part.value); j++ {
			b := part.value[j]
			if lineStart && b == '\t' {
				continue
			}
			trimmed.WriteByte(b)
			lineStart = b == '\n'
		}
		w[i].value = trimmed.String()
	}
}

func (p *astAdapter) parameter(n *syntax.ParamExp, depth int, mode literalMode) (piece, error) {
	quoted := mode != unquotedLiteral
	unsupported := func() (piece, error) {
		return piece{}, fmt.Errorf("unsupported parameter expansion at byte %d. Use $NAME, ${NAME}, $?, $#, $@, or $1", n.Pos().Offset()+1)
	}
	if n.Index != nil || len(n.Subscripts) != 0 {
		return piece{}, fmt.Errorf("shell array expansions are unsupported at byte %d", n.Pos().Offset()+1)
	}
	if !scalarParamShape(n) {
		return unsupported()
	}
	name := n.Param.Value
	if !validName(name) && !positionalName(name) && (len(name) != 1 || !strings.Contains("?@*#$", name)) {
		if len(name) == 1 && strings.Contains("0!-", name) {
			return piece{}, fmt.Errorf("special parameter %q is unsupported at byte %d. Use a named variable, $? or $$", "$"+name, n.Pos().Offset()+1)
		}
		return unsupported()
	}
	if !n.Length && n.Exp == nil && n.Slice == nil && n.Repl == nil {
		return piece{variable: true, value: name, quoted: quoted}, nil
	}
	if p.extended && n.Length && (name == "@" || name == "*") {
		// Both positional lengths have the value of $#.
		return piece{variable: true, value: "#", quoted: quoted}, nil
	}
	if !p.extended || name == "@" || name == "*" {
		return unsupported()
	}
	parameter := &parameterExpansion{name: name, length: n.Length}
	switch {
	case n.Slice != nil:
		for _, expr := range []syntax.ArithmExpr{n.Slice.Offset, n.Slice.Length} {
			if expr != nil {
				if err := p.validateArithmetic(expr, depth+1, false); err != nil {
					return piece{}, err
				}
			}
		}
		parameter.slice = n.Slice
	case n.Repl != nil:
		pattern, err := p.parameterOperand(n.Repl.Orig, depth, mode, true)
		if err != nil {
			return piece{}, err
		}
		replacement, err := p.parameterOperand(n.Repl.With, depth, mode, false)
		if err != nil {
			return piece{}, err
		}
		parameter.replace = &parameterReplacement{n.Repl.All, pattern, replacement}
	case n.Exp != nil:
		operator := n.Exp.Op
		switch {
		case operator == syntax.AssignUnset || operator == syntax.AssignUnsetOrNull:
			if !validName(name) {
				return unsupported()
			}
		case operator == syntax.DefaultUnset || operator == syntax.DefaultUnsetOrNull,
			operator == syntax.AlternateUnset || operator == syntax.AlternateUnsetOrNull,
			operator == syntax.ErrorUnset || operator == syntax.ErrorUnsetOrNull,
			scalarPatternOperator(operator):
		default:
			return unsupported()
		}
		operand, err := p.parameterOperand(n.Exp.Word, depth, mode, scalarPatternOperator(operator))
		if err != nil {
			return piece{}, err
		}
		parameter.op, parameter.operand = operator, operand
	}
	return piece{parameter: parameter, quoted: quoted}, nil
}

// Quotes enclosing the expansion affect the text operand's backslash
// interpretation, but pattern metacharacters keep their own quoting.
func (p *astAdapter) parameterOperand(w *syntax.Word, depth int, outer literalMode, pattern bool) (word, error) {
	if w == nil {
		return nil, nil
	}
	mode := outer
	if pattern {
		mode = unquotedLiteral
	}
	result, err := p.wordParts(w.Parts, depth+1, mode)
	if err != nil {
		return nil, err
	}
	if mode == unquotedLiteral && outer != hereDocLiteral {
		return markTildes(result, false, int(w.Pos().Offset()))
	}
	return result, nil
}

func scalarParamShape(n *syntax.ParamExp) bool {
	return n.Param != nil && n.Flags == nil && !n.Excl && !n.Width && !n.IsSet &&
		n.Split == syntax.OptUnset && n.GlobSubst == syntax.OptUnset && n.RcExpand == syntax.OptUnset &&
		n.NestedParam == nil && n.Index == nil && len(n.Subscripts) == 0 && len(n.Modifiers) == 0 &&
		n.Names == 0
}

func (p *astAdapter) validateArithmetic(x syntax.ArithmExpr, depth int, ternaryBranch bool) error {
	if x == nil {
		return fmt.Errorf("empty arithmetic expression")
	}
	if err := p.take(x.Pos(), depth); err != nil {
		return err
	}
	switch n := x.(type) {
	case *syntax.Word:
		if len(n.Parts) == 1 {
			switch part := n.Parts[0].(type) {
			case *syntax.Lit:
				v := part.Value
				// Bash accepts a bare hexadecimal prefix as zero, as does
				// decimalArithmetic for variable and [[ ]] operands.
				if v == "0x" || v == "0X" {
					part.Value = "0"
				}
				if validName(v) || len(v) > 0 && v[0] >= '0' && v[0] <= '9' {
					return nil
				}
			case *syntax.ParamExp:
				if scalarParamShape(part) && !part.Length && part.Exp == nil && part.Slice == nil && part.Repl == nil {
					name := part.Param.Value
					if validName(name) || positionalName(name) || len(name) == 1 && strings.Contains("#?$", name) {
						return nil
					}
				}
			}
		}
	case *syntax.ParenArithm:
		return p.validateArithmetic(n.X, depth+1, false)
	case *syntax.UnaryArithm:
		switch n.Op {
		case syntax.Plus, syntax.Minus, syntax.Not, syntax.BitNegation:
			return p.validateArithmetic(n.X, depth+1, false)
		}
	case *syntax.BinaryArithm:
		switch n.Op {
		case syntax.TernQuest:
			branch, ok := n.Y.(*syntax.BinaryArithm)
			if !ok || branch.Op != syntax.TernColon {
				break
			}
			if err := p.validateArithmetic(n.X, depth+1, false); err != nil {
				return err
			}
			return p.validateArithmetic(n.Y, depth+1, true)
		case syntax.TernColon:
			if !ternaryBranch {
				break
			}
			fallthrough
		case syntax.Add, syntax.Sub, syntax.Mul, syntax.Quo, syntax.Rem, syntax.Pow,
			syntax.Eql, syntax.Gtr, syntax.Lss, syntax.Neq, syntax.Leq, syntax.Geq,
			syntax.And, syntax.Or, syntax.Xor, syntax.Shr, syntax.Shl, syntax.AndArit, syntax.OrArit, syntax.Comma:
			if err := p.validateArithmetic(n.X, depth+1, false); err != nil {
				return err
			}
			if err := p.validateArithmetic(n.Y, depth+1, false); err != nil {
				return err
			}
			if n.Op == syntax.Shl || n.Op == syntax.Shr {
				// Linux Bash masks shift counts to six bits. Adapt the
				// validated expression once, preserving lazy evaluation
				// and the original source span of the right operand.
				end := n.Y.End()
				mask := &syntax.Lit{Value: "63", ValuePos: end, ValueEnd: end}
				n.Y = &syntax.BinaryArithm{Op: syntax.And, OpPos: end, X: n.Y, Y: &syntax.Word{Parts: []syntax.WordPart{mask}}}
			}
			return nil
		}
	}
	return fmt.Errorf("unsupported shell arithmetic expression at byte %d. Use integer arithmetic without assignments or indirect expansions", x.Pos().Offset()+1)
}

func dollarQuoteError(pos syntax.Pos) error {
	return fmt.Errorf("dollar-quoted strings are unsupported at byte %d. Use single quotes or double quotes", pos.Offset()+1)
}

func braceExpansionError(pos int) error {
	return fmt.Errorf("brace expansion is unsupported in the word at byte %d. List the alternatives explicitly or quote the braces for literal text", pos+1)
}

func commandSubstitutionError(pos int) error {
	return fmt.Errorf("backtick command substitution is unsupported at byte %d. Use $(...) or a pipeline", pos+1)
}

func arithmeticError(pos int) error {
	return fmt.Errorf("shell arithmetic and arithmetic substitution are unsupported at byte %d. Compute the value separately and use a literal or named variable", pos+1)
}

func positionalName(name string) bool {
	return name != "" && name != "0" && strings.Trim(name, "0123456789") == ""
}

func validName(name string) bool {
	return syntax.ValidName(name)
}

func isLiteral(w word, s string) bool {
	literal, ok := literalWord(w)
	return ok && literal == s
}

func literalWord(w word) (string, bool) {
	if len(w) != 1 {
		return "", false
	}
	part := w[0]
	return part.value, !part.quoted && !part.variable && !part.tilde && part.substitution == nil && part.parameter == nil && part.arithmetic == nil
}

// Tilde expansion uses the session's HOME. In assignments, a new tilde
// prefix can also start just after a colon.
func markTildes(w word, assignment bool, pos int) (word, error) {
	var result word
	atPrefix := true
	for index, p := range w {
		if p.quoted || p.variable || p.tilde || p.substitution != nil || p.parameter != nil || p.arithmetic != nil {
			result = append(result, p)
			atPrefix = false
			continue
		}
		start := 0
		for i := 0; i < len(p.value); i++ {
			c := p.value[i]
			if atPrefix && c == '~' {
				end := i + 1
				for end < len(p.value) && isTildeNameByte(p.value[end]) {
					end++
				}
				if end == len(p.value) && index == len(w)-1 ||
					end < len(p.value) && (p.value[end] == '/' || assignment && p.value[end] == ':') {
					if end > i+1 {
						return nil, fmt.Errorf("tilde expansion of %q is unsupported in the word at byte %d. Only ~ and ~/PATH expand, using HOME; use an explicit workspace path or quote the tilde for literal text", p.value[i:end], pos+1)
					}
					if i > start {
						result = append(result, piece{value: p.value[start:i]})
					}
					result = append(result, piece{tilde: true})
					start, atPrefix = end, false
					i = end - 1
					continue
				}
			}
			atPrefix = assignment && c == ':'
		}
		if start < len(p.value) || len(p.value) == 0 {
			result = append(result, piece{value: p.value[start:]})
		}
	}
	return result, nil
}

func isTildeNameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
		strings.IndexByte("_-+.", c) >= 0
}
