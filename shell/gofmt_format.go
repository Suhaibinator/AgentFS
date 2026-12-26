package shell

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/printer"
	"go/scanner"
	"go/token"
	"strings"
)

const maxGoTreeDepth = 1024

// go/printer constructs its indented text before writing to the caller.
// An output limit alone therefore can't bound deeply nested blocks. Use a
// lexical pass to cap parser work, nesting and potential indentation without
// counting brackets in strings or comments. Return the remaining allowance
// for extra indentation on each potential line of a source fragment.
func checkGoSource(ctx context.Context, src []byte) (maxIndent int, err error) {
	const maxDepth = 256
	if tooManyDiffLines(src) {
		return 0, fmt.Errorf("%w: too many source lines for gofmt", ErrIntermediateLimit)
	}
	var scan scanner.Scanner
	file := token.NewFileSet().AddFile("", -1, len(src))
	scan.Init(file, src, func(token.Position, string) {}, scanner.ScanComments)
	depth, indentWork, positions, buildBytes := 0, 0, 0, 0
	for count := 0; ; count++ {
		if count%1024 == 0 && ctx.Err() != nil {
			return 0, ctx.Err()
		}
		_, tok, literal := scan.Scan()
		switch tok {
		case token.EOF:
			return min(maxDepth, (defaultIntermediateBytes-indentWork)/max(1, positions)), nil
		case token.COMMENT:
			// Legacy build lines are joined into a single expression.
			// Printing it can repeatedly copy the accumulated prefix.
			if constraint.IsGoBuild(literal) || constraint.IsPlusBuild(literal) {
				buildBytes += len(literal)
				if buildBytes > 8<<10 {
					return 0, fmt.Errorf("%w: excessive Go build constraints", ErrIntermediateLimit)
				}
			}
			// A block comment is one token, but every line can be indented.
			// Allow for continuations at each operator precedence level,
			// a selector and a call between successive open delimiters.
			extra := strings.Count(literal, "\n")
			positions += extra
			indentWork += (1 + extra) * min(maxGoTreeDepth, 8*(depth+1))
		case token.LBRACE, token.LPAREN, token.LBRACK:
			depth++
		case token.RBRACE, token.RPAREN, token.RBRACK:
			depth = max(0, depth-1)
		}
		positions++
		indentWork += depth
		if count >= 1<<19 || depth > maxDepth || indentWork > defaultIntermediateBytes {
			return 0, fmt.Errorf("%w: Go source too complex to format", ErrIntermediateLimit)
		}
	}
}

// A long chain of operators or selectors can nest without any additional
// delimiters. The printer revisits earlier subexpressions to choose spacing
// and can indent each operand on a separate line.
func checkGoTree(ctx context.Context, file *ast.File) error {
	remaining := 1 << 24
	var err error
	ast.PreorderStack(file, nil, func(_ ast.Node, stack []ast.Node) bool {
		if err != nil {
			return false
		}
		remaining -= len(stack)
		if len(stack) > maxGoTreeDepth || remaining < 0 {
			err = fmt.Errorf("%w: Go expression too complex to format", ErrIntermediateLimit)
		} else {
			err = ctx.Err()
		}
		return err == nil
	})
	return err
}

// ast.SortImports removes duplicates and blank lines by repeatedly shifting
// the rest of the file's line table. Bound the possible number of entries
// moved before calling it. Use physical lines, ignoring //line directives.
func sortGoImports(set *token.FileSet, file *ast.File) error {
	if len(file.Imports) == 0 {
		return nil
	}
	const maxLineMoves = 1 << 28
	remaining := maxLineMoves / set.File(file.Package).LineCount()
	for _, decl := range file.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok || group.Tok != token.IMPORT {
			break
		}
		if group.Lparen.IsValid() && len(group.Specs) > 0 {
			remaining -= set.PositionFor(group.Rparen, false).Line - set.PositionFor(group.Lparen, false).Line + 1
			if remaining < 0 {
				return fmt.Errorf("%w: Go import blocks too large to sort", ErrIntermediateLimit)
			}
		}
	}
	ast.SortImports(set, file)
	return nil
}

// Only stdin accepts fragments. Parse them as declarations or statements
// inside a temporary package, keeping the original line numbers. The parser
// always gets virtual bytes, even for an empty file. A nil interface would
// ask it to read the host path.
func formatGoSource(ctx context.Context, name string, src []byte, stdin bool, limit int) ([]byte, error) {
	maxIndent, err := checkGoSource(ctx, src)
	if err != nil {
		return nil, err
	}
	set := token.NewFileSet()
	parse := func(data []byte) (*ast.File, error) {
		return parser.ParseFile(set, name, data, parser.ParseComments|parser.SkipObjectResolution)
	}
	file, err := parse(src)
	fragment := stdin && err != nil && strings.Contains(err.Error(), "expected 'package'")
	statements := false
	if fragment {
		file, err = parse(append([]byte("package p;"), src...))
		if err != nil && strings.Contains(err.Error(), "expected declaration") {
			statements = true
			wrapped := append([]byte("package p; func _() {"), src...)
			file, err = parse(append(wrapped, '\n', '\n', '}'))
		}
	}
	if err != nil {
		return nil, err
	}
	if err := checkGoTree(ctx, file); err != nil {
		return nil, err
	}
	if err := sortGoImports(set, file); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Match cmd/gofmt's number normalization. Calling go/format.Node on
	// grouped imports first prints the entire file into an unbounded buffer.
	const normalizeNumbers printer.Mode = 1 << 30
	cfg := printer.Config{Mode: printer.UseSpaces | printer.TabIndent | normalizeNumbers, Tabwidth: 8}
	var prefix, suffix []byte
	if fragment {
		trimmed := bytes.TrimLeft(src, " \t\n\r")
		leading := src[:len(src)-len(trimmed)]
		line := bytes.LastIndexByte(leading, '\n') + 1
		indent := bytes.Count(leading[line:], []byte{'\t'})
		if indent == 0 && bytes.IndexByte(leading[line:], ' ') >= 0 {
			indent = 1
		}
		if indent > maxIndent {
			return nil, fmt.Errorf("%w: excessive indentation in Go fragment", ErrIntermediateLimit)
		}
		cfg.Indent = indent
		if statements {
			cfg.Indent-- // undo the temporary function's indentation
		}
		prefix = append(bytes.Clone(leading[:line]), bytes.Repeat([]byte{'\t'}, indent)...)
		suffix = src[len(bytes.TrimRight(src, " \t\n\r")):]
	}
	out := &limitedBuffer{limit: limit}
	if fragment {
		// Allow for the wrapper, which isn't part of the returned text.
		out.limit += 2*len(prefix) + 64
	}
	if err := cfg.Fprint(out, set, file); err != nil {
		return nil, err
	}
	if !fragment {
		return out.Bytes(), nil
	}
	body := bytes.TrimSpace(out.Bytes())
	// A build constraint moves ahead of the synthetic package clause.
	// Never return a wrapper or silently drop the constraint.
	if !bytes.HasPrefix(body, []byte("package p")) {
		return nil, scanner.ErrorList{{
			Pos: token.Position{Filename: name},
			Msg: "include the package declaration when formatting build constraints",
		}}
	}
	if statements {
		_, body, _ = bytes.Cut(body, []byte("{"))
		body = bytes.TrimSuffix(body, []byte("}"))
	} else {
		body = bytes.TrimPrefix(body, []byte("package p"))
	}
	if body = bytes.TrimSpace(body); len(body) == 0 {
		return src, nil
	}
	return append(append(prefix, body...), suffix...), nil
}
