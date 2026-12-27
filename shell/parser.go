// This adapter targets mvdan/sh v3.15.0 at 967d10da4ad3279b595dfe8cb514839b2c443314.
package shell

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

const (
	maxScriptBytes = 64 << 10
	maxTokens      = 4096
	maxGroupDepth  = 64
)

type piece struct {
	value        string
	variable     bool
	quoted       bool
	tilde        bool
	substitution *commandSubstitution
	parameter    *parameterExpansion
	arithmetic   syntax.ArithmExpr
}

type word []piece
type commandSubstitution struct{ body []pipeline }

type redirect struct {
	fd       int
	operator string
	target   word
	spelling string // unexpanded target for an ambiguous redirect diagnostic
	body     word
}

// simpleCommand represents a simple command, compound command, or function
// definition. A compound command's redirections apply to its entire body.
// declarations marks operands which must expand as assignments.
type simpleCommand struct {
	line         uint
	words        []word
	redirects    []redirect
	group        []pipeline
	conditional  *ifClause
	loop         *loopClause
	selection    *caseClause
	test         *extendedTest
	function     *functionDefinition
	declarations map[int]bool
}

type pipeline struct {
	connector string
	commands  []simpleCommand
}

type ifClause struct {
	branches  []ifBranch
	otherwise []pipeline
}

type ifBranch struct{ condition, body []pipeline }

type loopClause struct {
	kind, name      string
	words           []word
	positional      bool
	condition, body []pipeline
}

type caseClause struct {
	subject word
	arms    []caseArm
}

type caseArm struct {
	patterns []word
	body     []pipeline
}

type functionDefinition struct {
	name, source string
	command      simpleCommand
}

type sourceSpan struct{ first, end int }

type astAdapter struct {
	parserSource
	extended bool
	tokens   int
	docs     map[*syntax.Redirect]sourceSpan
}

// parse uses mvdan/sh for grammar and converts only AgentFS's supported
// forms. This traverses the entire script before Engine runs any commands.
func parse(script string) ([]pipeline, error) { return parseWithPolicy(script, extendedShellSyntax) }

func parseWithPolicy(script string, extended bool) ([]pipeline, error) {
	if len(script) > maxScriptBytes || strings.IndexByte(script, 0) >= 0 {
		return nil, fmt.Errorf("shell input exceeds %d bytes or contains a NUL byte", maxScriptBytes)
	}
	source, file, err := parseUpstream(script, func(p *syntax.Parser, input *strings.Reader) (*syntax.File, error) {
		return p.Parse(input, "")
	})
	if err != nil {
		return nil, parseDiagnostic(script, err)
	}
	adapter := astAdapter{parserSource: source, extended: extended}
	if extended {
		adapter.collectDocuments(file)
	}
	return adapter.list(file.Stmts, 0)
}

func parseDiagnostic(script string, err error) error {
	var parseErr syntax.ParseError
	if !errors.As(err, &parseErr) {
		return err
	}
	message, pos := parseErr.Text, parseErr.Pos
	switch {
	case message == "expansions not allowed in heredoc words":
		return fmt.Errorf("here-document delimiters cannot use expansion syntax at byte %d. Use a literal name such as END", pos.Offset()+1)
	case strings.Contains(message, "matching quote"), strings.Contains(message, "matching '"), strings.Contains(message, "matching \""):
		return fmt.Errorf("unclosed quote at byte %d: %s", pos.Offset()+1, message)
	case strings.Contains(message, "matching }"):
		return fmt.Errorf("expected \"}\" to close the brace group at byte %d: %s", pos.Offset()+1, message)
	case strings.Contains(message, "matching )") && strings.Contains(script, "$("):
		return fmt.Errorf("unclosed command substitution at byte %d: %s", pos.Offset()+1, message)
	case strings.Contains(message, "matching fi"), strings.Contains(message, "close an if"):
		return fmt.Errorf("expected \"fi\" at byte %d: %s", pos.Offset()+1, message)
	case strings.Contains(message, "} can only"):
		return fmt.Errorf("unexpected \"}\" at byte %d: %s", pos.Offset()+1, message)
	}
	return err
}

func (p *astAdapter) take(pos syntax.Pos, depth int) error {
	if depth > maxGroupDepth {
		return fmt.Errorf("shell constructs are nested more than %d deep at byte %d", maxGroupDepth, pos.Offset()+1)
	}
	p.tokens++
	if p.tokens > maxTokens {
		return fmt.Errorf("shell input exceeds %d tokens", maxTokens)
	}
	return nil
}

func (p *astAdapter) list(stmts []*syntax.Stmt, depth int) ([]pipeline, error) {
	var result []pipeline
	for _, stmt := range stmts {
		if err := p.andOr(stmt, ";", depth, &result); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (p *astAdapter) andOr(stmt *syntax.Stmt, connector string, depth int, result *[]pipeline) error {
	if binary, ok := stmt.Cmd.(*syntax.BinaryCmd); ok && (binary.Op == syntax.AndStmt || binary.Op == syntax.OrStmt) {
		if err := p.checkBinary(stmt, binary, depth); err != nil {
			return err
		}
		if err := p.andOr(binary.X, connector, depth, result); err != nil {
			return err
		}
		return p.andOr(binary.Y, binary.Op.String(), depth, result)
	}
	current := pipeline{connector: connector}
	if err := p.stages(stmt, depth, &current.commands); err != nil {
		return err
	}
	*result = append(*result, current)
	return nil
}

func checkStatement(stmt *syntax.Stmt) error {
	switch {
	case stmt.Background, stmt.Disown:
		return fmt.Errorf("background commands are unsupported at byte %d. Use ; or && to run commands in sequence", stmt.Semicolon.Offset()+1)
	case stmt.Coprocess:
		return fmt.Errorf("shell coprocesses are unsupported at byte %d. Use a pipeline", stmt.Pos().Offset()+1)
	case stmt.Negated:
		return fmt.Errorf("shell negation is unsupported at byte %d. Use || to handle a failed command", stmt.Pos().Offset()+1)
	}
	return nil
}

func (p *astAdapter) checkBinary(stmt *syntax.Stmt, binary *syntax.BinaryCmd, depth int) error {
	if err := p.take(binary.OpPos, depth); err != nil {
		return err
	}
	if err := checkStatement(stmt); err != nil {
		return err
	}
	if len(stmt.Redirs) > 0 {
		return fmt.Errorf("redirection on a command list is unsupported at byte %d", stmt.Redirs[0].Pos().Offset()+1)
	}
	return nil
}

func (p *astAdapter) stages(stmt *syntax.Stmt, depth int, commands *[]simpleCommand) error {
	if binary, ok := stmt.Cmd.(*syntax.BinaryCmd); ok {
		if err := p.checkBinary(stmt, binary, depth); err != nil {
			return err
		}
		switch binary.Op {
		case syntax.Pipe:
			if err := p.stages(binary.X, depth, commands); err != nil {
				return err
			}
			return p.stages(binary.Y, depth, commands)
		case syntax.PipeAll:
			return fmt.Errorf("piping stderr is unsupported at byte %d. Redirect stderr with 2> or 2>> and then read the file", binary.OpPos.Offset()+1)
		}
		return fmt.Errorf("unsupported pipeline operator %q at byte %d", binary.Op, binary.OpPos.Offset()+1)
	}
	command, err := p.command(stmt, depth)
	if err == nil {
		*commands = append(*commands, command)
	}
	return err
}

func (p *astAdapter) command(stmt *syntax.Stmt, depth int) (simpleCommand, error) {
	var cmd simpleCommand
	cmd.line = stmt.Pos().Line()
	if err := checkStatement(stmt); err != nil {
		return cmd, err
	}
	if stmt.Semicolon.IsValid() {
		if err := p.take(stmt.Semicolon, depth); err != nil {
			return cmd, err
		}
	}
	var err error
	switch node := stmt.Cmd.(type) {
	case nil:
		// A redirection-only command is represented by a nil command.
	case *syntax.CallExpr:
		err = p.call(&cmd, node, depth)
	case *syntax.DeclClause:
		err = p.declarations(&cmd, node, depth)
	case *syntax.Block:
		if len(node.Stmts) == 0 {
			return cmd, fmt.Errorf("expected a command inside the brace group at byte %d", node.Pos().Offset()+1)
		}
		if err := p.take(node.Pos(), depth+1); err != nil {
			return cmd, err
		}
		cmd.group, err = p.list(node.Stmts, depth+1)
	case *syntax.IfClause:
		if !p.extended {
			return cmd, compoundSyntaxError("if", node.Pos())
		}
		cmd.conditional, err = p.conditional(node, depth+1)
	case *syntax.ForClause:
		if !p.extended || node.Select || node.Braces || node.Short {
			name := "for"
			if node.Select {
				name = "select"
			}
			return cmd, compoundSyntaxError(name, node.Pos())
		}
		cmd.loop, err = p.forLoop(node, depth+1)
	case *syntax.WhileClause:
		if !p.extended || node.Braces || node.Short {
			name := "while"
			if node.Until {
				name = "until"
			}
			return cmd, compoundSyntaxError(name, node.Pos())
		}
		cmd.loop, err = p.whileLoop(node, depth+1)
	case *syntax.CaseClause:
		if !p.extended || node.Braces {
			return cmd, compoundSyntaxError("case", node.Pos())
		}
		cmd.selection, err = p.selection(node, depth+1)
	case *syntax.FuncDecl:
		if !p.extended || node.RsrvWord || !node.Parens || node.Name == nil || !validName(node.Name.Value) {
			return cmd, fmt.Errorf("shell functions in this form are unsupported at byte %d. Use separate commands or a brace group", node.Pos().Offset()+1)
		}
		return p.function(stmt, node, depth+1)
	case *syntax.Subshell:
		return cmd, fmt.Errorf("standalone shell grouping is unsupported at byte %d. Use separate commands or pipelines", node.Pos().Offset()+1)
	case *syntax.TestClause:
		if !p.extended {
			return cmd, compoundSyntaxError("[[", node.Pos())
		}
		if err := p.take(node.Pos(), depth+1); err != nil {
			return cmd, err
		}
		cmd.test, err = p.extendedTest(node.X, depth+1)
	case *syntax.ArithmCmd, *syntax.LetClause:
		return cmd, arithmeticError(int(node.Pos().Offset()))
	case *syntax.CoprocClause:
		return cmd, fmt.Errorf("shell coprocesses are unsupported at byte %d. Use a pipeline", node.Pos().Offset()+1)
	default:
		return cmd, fmt.Errorf("shell command form %T is unsupported at byte %d", node, stmt.Pos().Offset()+1)
	}
	if err != nil {
		return cmd, err
	}
	cmd.redirects, err = p.redirects(stmt.Redirs, depth)
	return cmd, err
}

func checkCommandWord(w word, pos syntax.Pos) error {
	value, ok := literalWord(w)
	if !ok {
		return nil
	}
	switch value {
	case "then", "elif", "else", "fi", "in", "do", "done", "esac":
		return fmt.Errorf("unexpected shell keyword %q at byte %d", value, pos.Offset()+1)
	case "}":
		return fmt.Errorf("unexpected \"}\" at byte %d without an open brace group", pos.Offset()+1)
	case "[[", "]]":
		return fmt.Errorf("extended shell tests are unsupported at byte %d. Use a command that reports the condition through its exit status", pos.Offset()+1)
	case "function":
		return fmt.Errorf("the function keyword is unsupported at byte %d. Use separate commands or a brace group", pos.Offset()+1)
	case "coproc":
		return fmt.Errorf("shell coprocesses are unsupported at byte %d. Use a pipeline", pos.Offset()+1)
	}
	return nil
}

func compoundSyntaxError(name string, pos syntax.Pos) error {
	return fmt.Errorf("compound shell syntax %q is unsupported at byte %d. Use separate commands, &&, or ||", name, pos.Offset()+1)
}

func (p *astAdapter) conditional(node *syntax.IfClause, depth int) (*ifClause, error) {
	result := &ifClause{}
	for branch := node; branch != nil; branch = branch.Else {
		if err := p.take(branch.Pos(), depth); err != nil {
			return nil, err
		}
		body, err := p.list(branch.Then, depth)
		if err != nil {
			return nil, err
		}
		if !branch.ThenPos.IsValid() {
			result.otherwise = body
			break
		}
		condition, err := p.list(branch.Cond, depth)
		if err != nil {
			return nil, err
		}
		result.branches = append(result.branches, ifBranch{condition, body})
	}
	return result, nil
}

func (p *astAdapter) forLoop(node *syntax.ForClause, depth int) (*loopClause, error) {
	if err := p.take(node.Pos(), depth); err != nil {
		return nil, err
	}
	iterator, ok := node.Loop.(*syntax.WordIter)
	if !ok {
		return nil, arithmeticError(int(node.Pos().Offset()))
	}
	result := &loopClause{kind: "for", name: iterator.Name.Value, positional: !iterator.InPos.IsValid()}
	for _, item := range iterator.Items {
		w, err := p.word(item, depth, ordinaryWord)
		if err != nil {
			return nil, err
		}
		result.words = append(result.words, w)
	}
	body, err := p.list(node.Do, depth)
	result.body = body
	return result, err
}

func (p *astAdapter) whileLoop(node *syntax.WhileClause, depth int) (*loopClause, error) {
	if err := p.take(node.Pos(), depth); err != nil {
		return nil, err
	}
	result := &loopClause{kind: "while"}
	if node.Until {
		result.kind = "until"
	}
	var err error
	result.condition, err = p.list(node.Cond, depth)
	if err != nil {
		return nil, err
	}
	result.body, err = p.list(node.Do, depth)
	return result, err
}

func (p *astAdapter) selection(node *syntax.CaseClause, depth int) (*caseClause, error) {
	if err := p.take(node.Pos(), depth); err != nil {
		return nil, err
	}
	subject, err := p.word(node.Word, depth, ordinaryWord)
	if err != nil {
		return nil, err
	}
	result := &caseClause{subject: subject}
	for _, item := range node.Items {
		if item.OpPos.IsValid() && item.Op != syntax.Break {
			return nil, fmt.Errorf("case fallthrough %q is unsupported at byte %d. End the case arm with ;;", item.Op, item.OpPos.Offset()+1)
		}
		var arm caseArm
		for _, pattern := range item.Patterns {
			w, err := p.word(pattern, depth, casePatternWord)
			if err != nil {
				return nil, err
			}
			arm.patterns = append(arm.patterns, w)
		}
		arm.body, err = p.list(item.Stmts, depth)
		if err != nil {
			return nil, err
		}
		result.arms = append(result.arms, arm)
	}
	return result, nil
}

func (p *astAdapter) function(stmt *syntax.Stmt, node *syntax.FuncDecl, depth int) (simpleCommand, error) {
	if err := p.take(node.Pos(), depth); err != nil {
		return simpleCommand{}, err
	}
	if _, ok := node.Body.Cmd.(*syntax.Block); !ok {
		return simpleCommand{}, fmt.Errorf("expected a brace group for shell function %q at byte %d", node.Name.Value, node.Pos().Offset()+1)
	}
	body, err := p.command(node.Body, depth)
	if err != nil {
		return simpleCommand{}, err
	}
	redirects, err := p.redirects(stmt.Redirs, depth)
	if err != nil {
		return simpleCommand{}, err
	}
	body.redirects = append(body.redirects, redirects...)
	return simpleCommand{function: &functionDefinition{
		name: node.Name.Value, source: p.functionSource(stmt, node), command: body,
	}}, nil
}

func (p *astAdapter) collectDocuments(tree syntax.Node) {
	p.docs = make(map[*syntax.Redirect]sourceSpan)
	syntax.Walk(tree, func(node syntax.Node) bool {
		doc, ok := node.(*syntax.Redirect)
		if !ok || !doc.ClosePos.IsValid() {
			return true
		}
		closeOffset := int(doc.ClosePos.Offset())
		first := closeOffset
		if doc.Hdoc != nil {
			first = int(doc.Hdoc.Pos().Offset())
		}
		first = strings.LastIndexByte(p.script[:first], '\n') + 1
		end := len(p.script)
		if newline := strings.IndexByte(p.script[closeOffset:], '\n'); newline >= 0 {
			end = closeOffset + newline + 1
		}
		p.docs[doc] = sourceSpan{first, end}
		return true
	})
}

// A heredoc may follow a sibling on the same physical line. Keep only the
// declaration text and the document spans owned by the declaration.
func (p *astAdapter) functionSource(stmt *syntax.Stmt, node *syntax.FuncDecl) string {
	first, end := int(node.Pos().Offset()), int(node.Body.Cmd.End().Offset())
	for _, redirects := range [][]*syntax.Redirect{node.Body.Redirs, stmt.Redirs} {
		for _, redirect := range redirects {
			end = max(end, int(redirect.Word.End().Offset()))
		}
	}
	if len(p.docs) == 0 {
		return p.originalSlice(first, end)
	}
	owned := make(map[*syntax.Redirect]bool)
	syntax.Walk(stmt, func(n syntax.Node) bool {
		if redirect, ok := n.(*syntax.Redirect); ok {
			owned[redirect] = true
		}
		return true
	})
	var omit, appendAfter []sourceSpan
	for redirect, span := range p.docs {
		switch {
		case !owned[redirect] && span.first >= first && span.end <= end:
			omit = append(omit, span)
		case owned[redirect] && span.first >= end:
			appendAfter = append(appendAfter, span)
		}
	}
	byStart := func(a, b sourceSpan) int { return a.first - b.first }
	slices.SortFunc(omit, byStart)
	slices.SortFunc(appendAfter, byStart)
	var source strings.Builder
	cursor := first
	for _, span := range omit {
		if span.first >= cursor {
			source.WriteString(p.originalSlice(cursor, span.first))
		}
		cursor = max(cursor, span.end)
	}
	source.WriteString(p.originalSlice(cursor, end))
	if len(appendAfter) != 0 {
		source.WriteByte('\n')
		for _, span := range appendAfter {
			cursor = max(cursor, span.first)
			if cursor < span.end {
				source.WriteString(p.originalSlice(cursor, span.end))
				cursor = span.end
			}
		}
	}
	return source.String()
}

func (p *astAdapter) assignments(cmd *simpleCommand, assignments []*syntax.Assign, depth int) error {
	for _, a := range assignments {
		w, err := p.assign(a, depth)
		if err != nil {
			return err
		}
		cmd.words = append(cmd.words, w)
	}
	return nil
}

func (p *astAdapter) call(cmd *simpleCommand, call *syntax.CallExpr, depth int) error {
	if err := p.assignments(cmd, call.Assigns, depth); err != nil {
		return err
	}
	var name string
	for index, arg := range call.Args {
		if name == "export" || name == "local" && p.extended {
			if a := declarationAssignment(arg); a != nil {
				if err := p.declarationArg(cmd, name, a, depth); err != nil {
					return err
				}
				continue
			}
		}
		w, err := p.word(arg, depth, ordinaryWord)
		if err != nil {
			return err
		}
		if index == 0 {
			if err := checkCommandWord(w, arg.Pos()); err != nil {
				return err
			}
			name, _ = literalWord(w)
		}
		cmd.words = append(cmd.words, w)
	}
	return nil
}

// POSIX syntax represents export and local as ordinary utility calls.
func declarationAssignment(arg *syntax.Word) *syntax.Assign {
	literal, ok := arg.Parts[0].(*syntax.Lit)
	if !ok {
		return nil
	}
	name, value, ok := strings.Cut(literal.Value, "=")
	if !ok || !validName(name) {
		return nil
	}
	n := *literal
	n.Value = name
	a := &syntax.Assign{Name: &n}
	parts := arg.Parts[1:]
	if value != "" {
		v := *literal
		v.Value = value
		parts = append([]syntax.WordPart{&v}, parts...)
	}
	if len(parts) > 0 {
		a.Value = &syntax.Word{Parts: parts}
	}
	return a
}

func (p *astAdapter) assign(a *syntax.Assign, depth int) (word, error) {
	if a.Index != nil || a.Array != nil {
		return nil, fmt.Errorf("shell arrays are unsupported at byte %d", a.Pos().Offset()+1)
	}
	if a.Append {
		return nil, fmt.Errorf("append assignment is unsupported at byte %d", a.Pos().Offset()+1)
	}
	if a.Naked {
		if a.Name != nil {
			if err := p.take(a.Name.Pos(), depth); err != nil {
				return nil, err
			}
			return word{{value: a.Name.Value}}, nil
		}
		return p.word(a.Value, depth, ordinaryWord)
	}
	w := word{{value: a.Name.Value + "="}}
	if a.Value == nil || len(a.Value.Parts) == 0 {
		if err := p.take(a.Name.Pos(), depth); err != nil {
			return nil, err
		}
		return w, nil
	}
	value, err := p.word(a.Value, depth, assignmentWord)
	return append(w, value...), err
}

func (p *astAdapter) declarations(cmd *simpleCommand, node *syntax.DeclClause, depth int) error {
	if err := p.assignments(cmd, node.Assigns, depth); err != nil {
		return err
	}
	kind := node.Variant.Value
	switch {
	case kind == "export", kind == "local" && p.extended:
	case kind == "local":
		// Keep the old utility lookup behavior where local is unavailable.
	default:
		return fmt.Errorf("shell declaration %q is unsupported at byte %d", kind, node.Pos().Offset()+1)
	}
	if err := p.take(node.Variant.Pos(), depth); err != nil {
		return err
	}
	cmd.words = append(cmd.words, word{{value: kind}})
	for _, a := range node.Args {
		if err := p.declarationArg(cmd, kind, a, depth); err != nil {
			return err
		}
	}
	return nil
}

func (p *astAdapter) declarationArg(cmd *simpleCommand, kind string, a *syntax.Assign, depth int) error {
	if kind == "export" && p.extended && !a.Naked && a.Value != nil && a.Array == nil && a.Index == nil && !a.Append {
		return p.exportAssignment(cmd, a, depth)
	}
	w, err := p.assign(a, depth)
	if err != nil {
		return err
	}
	appendDeclaration(cmd, w, !a.Naked && (kind == "export" || p.extended))
	return nil
}

func appendDeclaration(cmd *simpleCommand, w word, assignment bool) {
	if assignment {
		if cmd.declarations == nil {
			cmd.declarations = make(map[int]bool)
		}
		cmd.declarations[len(cmd.words)] = true
	}
	cmd.words = append(cmd.words, w)
}

func (p *astAdapter) exportAssignment(cmd *simpleCommand, a *syntax.Assign, depth int) error {
	value := *a.Value
	// SplitBraces mutates the Word's Parts; keep the parsed source tree intact.
	value.Parts = slices.Clone(value.Parts)
	if !syntax.SplitBraces(&value) {
		w, err := p.assign(a, depth)
		if err != nil {
			return err
		}
		appendDeclaration(cmd, w, true)
		return nil
	}
	return p.exportAlternatives(cmd, a, value.Parts, depth)
}

func (p *astAdapter) exportAlternatives(cmd *simpleCommand, a *syntax.Assign, parts []syntax.WordPart, depth int) error {
	for i, part := range parts {
		b, ok := part.(*syntax.BraceExp)
		if !ok {
			continue
		}
		if b.Sequence {
			return fmt.Errorf("brace sequences in export are unsupported at byte %d", a.Pos().Offset()+1)
		}
		if err := p.take(a.Pos(), depth); err != nil {
			return err
		}
		for _, alternative := range b.Elems {
			expanded := make([]syntax.WordPart, 0, len(parts)-1+len(alternative.Parts))
			expanded = append(expanded, parts[:i]...)
			expanded = append(expanded, alternative.Parts...)
			expanded = append(expanded, parts[i+1:]...)
			if err := p.exportAlternatives(cmd, a, expanded, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	assign := *a
	assign.Value = &syntax.Word{Parts: parts}
	w, err := p.assign(&assign, depth)
	if err != nil {
		return err
	}
	appendDeclaration(cmd, w, true)
	return nil
}

func (p *astAdapter) redirects(items []*syntax.Redirect, depth int) ([]redirect, error) {
	var result []redirect
	for _, item := range items {
		r, err := p.redirection(item, depth)
		if err != nil {
			return nil, err
		}
		result = append(result, r)
	}
	return result, nil
}

func (p *astAdapter) redirection(item *syntax.Redirect, depth int) (redirect, error) {
	if err := p.take(item.Pos(), depth); err != nil {
		return redirect{}, err
	}
	operator := item.Op.String()
	invalid := func() error {
		spelling := operator
		if item.N != nil {
			spelling = item.N.Value + operator
			if item.Op == syntax.DplOut {
				spelling = item.N.Value + ">"
			}
		}
		return fmt.Errorf("redirection %q is unsupported at byte %d. Use <, <<, >, >>, 2>, 2>>, 2>&1, or >&2 (descriptors 0, 1, and 2 only)", spelling, item.Pos().Offset()+1)
	}
	fd := 1
	switch item.Op {
	case syntax.RdrIn, syntax.Hdoc, syntax.DashHdoc:
		fd = 0
	case syntax.RdrOut, syntax.AppOut, syntax.DplOut:
	default:
		return redirect{}, invalid()
	}
	if item.N != nil {
		switch item.N.Value {
		case "0", "1", "2":
			number := int(item.N.Value[0] - '0')
			if (number == 0) != (fd == 0) {
				return redirect{}, invalid()
			}
			fd = number
		default:
			return redirect{}, invalid()
		}
	}
	r := redirect{fd: fd, operator: operator}
	if isHereDocument(operator) {
		if !item.ClosePos.IsValid() {
			return redirect{}, fmt.Errorf("missing here-document delimiter at byte %d", item.Pos().Offset()+1)
		}
		delimiter, err := p.word(item.Word, depth, literalDelimiterWord)
		if err != nil {
			return redirect{}, err
		}
		if p.escapedDelimiter(item.Word.Pos()) {
			r.body, err = p.expandableDocument(item, depth)
			return r, err
		}
		quoted := slices.ContainsFunc(delimiter, func(part piece) bool { return part.quoted })
		mode := hereDocWord
		switch {
		case quoted && item.Op == syntax.DashHdoc:
			mode = literalHereDocTabsWord
		case quoted:
			mode = literalHereDocWord
		case item.Op == syntax.DashHdoc:
			mode = hereDocTabsWord
		}
		body, err := p.word(item.Hdoc, depth, mode)
		r.body = body
		return r, err
	}
	target, err := p.word(item.Word, depth, ordinaryWord)
	if err != nil {
		return redirect{}, err
	}
	if item.Op == syntax.DplOut && !isLiteral(target, "1") && !isLiteral(target, "2") {
		return redirect{}, fmt.Errorf("redirection \">&\" at byte %d needs descriptor 1 or 2. Use > FILE 2>&1 to send both streams to a file", item.Pos().Offset()+1)
	}
	r.target = target
	r.spelling = p.redirectSpelling(item.Word)
	return r, nil
}

// Bash reports the unexpanded word, removing line continuations and
// formatting commands inside substitutions. Preserve quotes and escapes
// even when they make no difference to the target after expansion.
func (p *astAdapter) redirectSpelling(w *syntax.Word) string {
	raw := p.originalSlice(int(w.Pos().Offset()), int(w.End().Offset()))
	if !strings.Contains(raw, "$(") && !strings.Contains(raw, "\\\n") {
		return raw
	}
	var text strings.Builder
	printer := syntax.NewPrinter(syntax.SpaceRedirects(true), syntax.SingleLine(true))
	if err := printer.Print(&text, w); err != nil {
		return raw
	}
	return p.restoreCR(text.String())
}

func isHereDocument(operator string) bool { return operator == "<<" || operator == "<<-" }
