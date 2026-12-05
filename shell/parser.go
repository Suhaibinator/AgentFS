package shell

import (
	"fmt"
	"slices"
	"strings"
)

const (
	maxScriptBytes = 64 << 10
	maxTokens      = 4096
	maxGroupDepth  = 64
	endOfInput     = "end of input"
)

type piece struct {
	value        string
	variable     bool
	quoted       bool
	tilde        bool // an unquoted tilde-prefix, which expands to HOME
	substitution *commandSubstitution
}

type word []piece

type commandSubstitution struct{ body []pipeline }

type token struct {
	operator string
	word     word
	pos, end int
	document *hereDocument
	fd       int  // the descriptor a redirection operator applies to
	redirect bool // operator is a redirection
	braces   bool // the word has an unquoted brace expansion
}

type redirect struct {
	fd       int
	operator string // <, <<, <<-, >, >>, or >& (descriptor duplication)
	target   word
	document *hereDocument
}

// simpleCommand represents a simple command, compound command, or function
// definition. A compound command's redirections apply to its entire body.
// declarations marks the operands of export that expand as assignments.
type simpleCommand struct {
	words        []word
	redirects    []redirect
	group        []pipeline
	conditional  *ifClause
	loop         *loopClause
	selection    *caseClause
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

// functionSource is filled after all of this parser's here-documents have
// been read, including any deferred past the end of the definition itself.
type functionSource struct {
	definition *functionDefinition
	first, end int // token range, with an exclusive end
}

type parser struct {
	lexer   lexer
	tokens  []token
	i       int
	depth   int
	lexErr  error
	sources []functionSource
}

func parse(script string) ([]pipeline, error) {
	if len(script) > maxScriptBytes || strings.IndexByte(script, 0) >= 0 {
		return nil, fmt.Errorf("shell input exceeds %d bytes or contains a NUL byte", maxScriptBytes)
	}
	p := parser{lexer: lexer{script: script, budget: &tokenBudget{}}}
	return p.parseList(0, endOfInput)
}

func parseSubstitution(script string, start int, budget *tokenBudget, depth int) (*commandSubstitution, int, error) {
	if strings.HasPrefix(script[start:], "$((") {
		return nil, start, arithmeticError(start)
	}
	if depth == maxGroupDepth {
		return nil, start, syntaxDepthError(start)
	}
	p := parser{lexer: lexer{script: script, pos: start + 2, budget: budget}, depth: depth + 1}
	body, err := p.parseList(start, ")")
	if err != nil {
		return nil, start, err
	}
	return &commandSubstitution{body: body}, p.lexer.pos, nil
}

func (p *parser) parseList(start int, end string) ([]pipeline, error) {
	body, err := p.list(end)
	if p.lexErr != nil {
		return nil, p.lexErr
	}
	if err != nil {
		return nil, err
	}
	if end == ")" && p.peek(0).operator != ")" {
		return nil, fmt.Errorf("expected %q to close command substitution at byte %d", end, start+1)
	}
	if len(p.lexer.pending) != 0 {
		return nil, fmt.Errorf("expected a newline and a here-document body")
	}
	for _, source := range p.sources {
		p.saveFunctionSource(source)
	}
	return body, nil
}

func (p *parser) peek(offset int) token {
	for p.i+offset >= len(p.tokens) && p.lexErr == nil {
		if len(p.tokens) != 0 && p.tokens[len(p.tokens)-1].operator == endOfInput {
			return p.tokens[len(p.tokens)-1]
		}
		var next token
		next, p.lexErr = p.lexer.next(p.depth)
		if p.lexErr != nil {
			break
		}
		p.tokens = append(p.tokens, next)
	}
	if p.lexErr != nil {
		return token{operator: endOfInput, pos: p.lexer.pos}
	}
	return p.tokens[p.i+offset]
}

func (p *parser) take() token {
	item := p.peek(0)
	if item.operator != endOfInput {
		p.i++
	}
	return item
}

func (p *parser) skipNewlines() {
	for p.peek(0).operator == "\n" {
		p.take()
	}
}

func (p *parser) reservedWord(value string) bool {
	item := p.peek(0)
	return item.operator == "" && isLiteral(item.word, value)
}

func (p *parser) atEnd(stops []string) bool {
	item := p.peek(0)
	// An outer closing token also stops an inner list. Its caller can then
	// report which closing token was missing from the inner construct.
	nested := !slices.Contains(stops, endOfInput)
	if item.operator != "" {
		return item.operator == endOfInput || slices.Contains(stops, item.operator) ||
			nested && (item.operator == ")" || item.operator == ";;")
	}
	value, ok := literalWord(item.word)
	return ok && (slices.Contains(stops, value) || nested && value == "}")
}

// list parses and-or lists up to an ending word or operator in command
// position. A pipeline can be followed immediately by a closing operator.
func (p *parser) list(stops ...string) ([]pipeline, error) {
	var result []pipeline
	connector := ";"
	for {
		p.skipNewlines()
		if p.atEnd(stops) {
			if connector == "&&" || connector == "||" {
				return nil, fmt.Errorf("expected a command after %q", connector)
			}
			return result, nil
		}
		current, err := p.pipeline(connector)
		if err != nil {
			return nil, err
		}
		result = append(result, current)
		if p.atEnd(stops) {
			return result, nil
		}
		next := p.take()
		switch next.operator {
		case ";", "\n", "&&", "||":
			connector = next.operator
		case "":
			last := current.commands[len(current.commands)-1]
			if last.group != nil {
				return nil, fmt.Errorf("unexpected word after a brace group at byte %d. Put ; or a newline after %q", next.pos+1, "}")
			}
			return nil, fmt.Errorf("expected ; or a newline before the word at byte %d", next.pos+1)
		default:
			return nil, unexpectedOperator(next)
		}
	}
}

func (p *parser) pipeline(connector string) (pipeline, error) {
	current := pipeline{connector: connector}
	for {
		command, err := p.command()
		if err != nil {
			return pipeline{}, err
		}
		current.commands = append(current.commands, command)
		if p.peek(0).operator != "|" {
			return current, nil
		}
		p.take()
		p.skipNewlines()
	}
}

func (p *parser) command() (simpleCommand, error) {
	item := p.peek(0)
	if keyword, ok := literalWord(item.word); ok {
		switch keyword {
		case "{", "if", "for", "while", "until", "case":
			return p.compound(keyword)
		case "}":
			return simpleCommand{}, fmt.Errorf("unexpected %q at byte %d without an open brace group", keyword, item.pos+1)
		case "then", "elif", "else", "fi", "in", "do", "done", "esac":
			return simpleCommand{}, fmt.Errorf("unexpected shell keyword %q at byte %d", keyword, item.pos+1)
		case "select":
			return simpleCommand{}, fmt.Errorf("compound shell syntax %q is unsupported at byte %d. Use for", keyword, item.pos+1)
		case "function":
			return simpleCommand{}, fmt.Errorf("the %q keyword for shell functions is unsupported at byte %d. Use name() { ...; }", keyword, item.pos+1)
		case "!":
			return simpleCommand{}, fmt.Errorf("shell negation is unsupported at byte %d. Use || to handle a failed command", item.pos+1)
		case "[[", "]]":
			return simpleCommand{}, fmt.Errorf("extended shell tests are unsupported at byte %d. Use a command that reports the condition through its exit status", item.pos+1)
		case "coproc":
			return simpleCommand{}, fmt.Errorf("shell coprocesses are unsupported at byte %d. Use a pipeline", item.pos+1)
		}
		if validName(keyword) && p.peek(1).operator == "(" {
			return p.function(keyword)
		}
	}
	return p.simple()
}

func literalWord(w word) (string, bool) {
	if len(w) != 1 || w[0].quoted || w[0].variable || w[0].tilde || w[0].substitution != nil {
		return "", false
	}
	return w[0].value, true
}

func unexpectedOperator(item token) error {
	switch item.operator {
	case "(", ")":
		return fmt.Errorf("unexpected %q at byte %d. Standalone shell grouping is unsupported. Use separate commands or pipelines", item.operator, item.pos+1)
	case endOfInput:
		return fmt.Errorf("expected a command at end of input")
	default:
		return fmt.Errorf("unexpected %q at byte %d", item.operator, item.pos+1)
	}
}

func syntaxDepthError(pos int) error {
	return fmt.Errorf("shell constructs are nested more than %d deep at byte %d", maxGroupDepth, pos+1)
}

func (p *parser) compound(keyword string) (simpleCommand, error) {
	var command simpleCommand
	opening := p.take()
	if p.depth == maxGroupDepth {
		return command, syntaxDepthError(opening.pos)
	}
	p.depth++
	defer func() { p.depth-- }()
	var err error
	switch keyword {
	case "{":
		command.group, err = p.braceGroup(opening.pos)
	case "if":
		command.conditional, err = p.conditional(opening.pos)
	case "for", "while", "until":
		command.loop, err = p.loop(keyword, opening.pos)
	case "case":
		command.selection, err = p.selection(opening.pos)
	}
	if err != nil {
		return command, err
	}
	for p.peek(0).redirect {
		if err := p.redirection(&command); err != nil {
			return command, err
		}
	}
	return command, nil
}

func (p *parser) braceGroup(pos int) ([]pipeline, error) {
	body, err := p.list("}")
	if err != nil {
		return nil, err
	}
	if !p.reservedWord("}") {
		return nil, fmt.Errorf("expected %q to close the brace group at byte %d", "}", pos+1)
	}
	if len(body) == 0 {
		return nil, fmt.Errorf("expected a command inside the brace group at byte %d", pos+1)
	}
	p.take()
	return body, nil
}

func (p *parser) requiredList(construct string, pos int, stops ...string) ([]pipeline, error) {
	body, err := p.list(stops...)
	if err == nil && len(body) == 0 {
		err = fmt.Errorf("expected a command inside %q at byte %d", construct, pos+1)
	}
	return body, err
}

func (p *parser) expectWord(value, construct string, pos int) error {
	if !p.reservedWord(value) {
		return fmt.Errorf("expected %q in %q at byte %d", value, construct, pos+1)
	}
	p.take()
	return nil
}

func (p *parser) conditional(pos int) (*ifClause, error) {
	result := &ifClause{}
	for {
		condition, err := p.requiredList("if", pos, "then")
		if err != nil {
			return nil, err
		}
		if err := p.expectWord("then", "if", pos); err != nil {
			return nil, err
		}
		body, err := p.requiredList("if", pos, "elif", "else", "fi")
		if err != nil {
			return nil, err
		}
		result.branches = append(result.branches, ifBranch{condition, body})
		if !p.reservedWord("elif") {
			break
		}
		p.take()
	}
	if p.reservedWord("else") {
		p.take()
		var err error
		result.otherwise, err = p.requiredList("if", pos, "fi")
		if err != nil {
			return nil, err
		}
	}
	return result, p.expectWord("fi", "if", pos)
}

func (p *parser) loop(kind string, pos int) (*loopClause, error) {
	result := &loopClause{kind: kind}
	var err error
	if kind == "for" {
		err = p.forHeader(result, pos)
	} else {
		result.condition, err = p.requiredList(kind, pos, "do")
	}
	if err != nil {
		return nil, err
	}
	if err := p.expectWord("do", kind, pos); err != nil {
		return nil, err
	}
	result.body, err = p.requiredList(kind, pos, "done")
	if err != nil {
		return nil, err
	}
	return result, p.expectWord("done", kind, pos)
}

func (p *parser) forHeader(loop *loopClause, pos int) error {
	name := p.take()
	value, ok := literalWord(name.word)
	if !ok || !validName(value) {
		return fmt.Errorf("expected a variable name in %q at byte %d", "for", pos+1)
	}
	loop.name = value
	p.skipNewlines()
	loop.positional = !p.reservedWord("in")
	if !loop.positional {
		p.take()
		for p.peek(0).operator == "" {
			item, err := p.takeWord("for word")
			if err != nil {
				return err
			}
			loop.words = append(loop.words, item)
		}
		if next := p.peek(0); next.operator != ";" && next.operator != "\n" {
			return fmt.Errorf("expected ; or a newline before %q in %q at byte %d", "do", "for", pos+1)
		}
	}
	if p.peek(0).operator == ";" {
		p.take()
	}
	p.skipNewlines()
	return nil
}

func (p *parser) selection(pos int) (*caseClause, error) {
	subject, err := p.takeWord("case subject")
	if err != nil {
		return nil, err
	}
	p.skipNewlines()
	if err := p.expectWord("in", "case", pos); err != nil {
		return nil, err
	}
	result := &caseClause{subject: subject}
	for {
		p.skipNewlines()
		if p.reservedWord("esac") || p.peek(0).operator == endOfInput {
			break
		}
		arm, err := p.caseArm()
		if err != nil {
			return nil, err
		}
		result.arms = append(result.arms, arm)
		if p.peek(0).operator != ";;" {
			break
		}
		p.take()
	}
	return result, p.expectWord("esac", "case", pos)
}

func (p *parser) caseArm() (caseArm, error) {
	var arm caseArm
	if p.peek(0).operator == "(" {
		p.take()
	}
	for {
		pattern, err := p.takeWord("case pattern")
		if err != nil {
			return arm, err
		}
		arm.patterns = append(arm.patterns, pattern)
		next := p.take()
		if next.operator == ")" {
			break
		}
		if next.operator != "|" {
			return arm, fmt.Errorf("expected | or ) after the case pattern at byte %d", next.pos+1)
		}
	}
	var err error
	arm.body, err = p.list(";;", "esac")
	return arm, err
}

func (p *parser) takeWord(context string) (word, error) {
	item := p.take()
	if item.operator != "" {
		return nil, fmt.Errorf("expected %s at byte %d", context, item.pos+1)
	}
	if item.braces {
		return nil, braceExpansionError(item.pos)
	}
	return item.word, nil
}

func (p *parser) function(name string) (simpleCommand, error) {
	first := p.i
	start := p.take()
	p.take() // (
	if p.take().operator != ")" {
		return simpleCommand{}, fmt.Errorf("expected () after shell function name %q at byte %d", name, start.pos+1)
	}
	p.skipNewlines()
	if !p.reservedWord("{") {
		return simpleCommand{}, fmt.Errorf("expected a brace group for shell function %q at byte %d", name, start.pos+1)
	}
	body, err := p.compound("{")
	if err != nil {
		return simpleCommand{}, err
	}
	definition := &functionDefinition{name: name, command: body}
	p.sources = append(p.sources, functionSource{definition, first, p.i})
	return simpleCommand{function: definition}, nil
}

func (p *parser) saveFunctionSource(source functionSource) {
	start, end := p.tokens[source.first].pos, p.tokens[source.end-1].end
	var definition strings.Builder
	// A here-document opened by an earlier command on the same line can
	// appear within the raw span of this definition. Its content belongs
	// to that earlier command, so omit it from the saved function source.
	cursor := start
	for _, item := range p.tokens[:source.first] {
		doc := item.document
		if doc != nil && doc.start >= cursor && doc.end <= end {
			definition.WriteString(p.lexer.script[cursor:doc.start])
			cursor = doc.end
		}
	}
	definition.WriteString(p.lexer.script[cursor:end])
	// Bodies read after the closing brace or its redirects still belong
	// to the function. Move only those bodies after the definition.
	addedNewline := false
	for _, item := range p.tokens[source.first:source.end] {
		doc := item.document
		if doc == nil || doc.start < end {
			continue
		}
		if !addedNewline {
			definition.WriteByte('\n')
			addedNewline = true
		}
		definition.WriteString(p.lexer.script[doc.start:doc.end])
	}
	source.definition.source = definition.String()
}

func (p *parser) simple() (simpleCommand, error) {
	var command simpleCommand
	assignmentsAllowed, declaration := true, false
	for {
		item := p.peek(0)
		switch {
		case item.operator == "":
			// Assignments and assignment operands of export get tilde
			// expansion after "=" and ":" but no brace expansion.
			_, _, assigned := assignment(item.word)
			operand := declaration && assigned
			if assignmentsAllowed && !assigned {
				assignmentsAllowed = false
				declaration = isLiteral(item.word, "export")
			}
			if assignmentsAllowed || operand {
				marked, err := markTildes(item.word, true, item.pos)
				if err != nil {
					return command, err
				}
				item.word = marked
				if operand {
					if command.declarations == nil {
						command.declarations = make(map[int]bool)
					}
					command.declarations[len(command.words)] = true
				}
			} else if item.braces {
				return command, braceExpansionError(item.pos)
			}
			command.words = append(command.words, item.word)
			p.take()
		case item.redirect:
			if err := p.redirection(&command); err != nil {
				return command, err
			}
		default:
			if len(command.words) == 0 && len(command.redirects) == 0 {
				return command, unexpectedOperator(item)
			}
			return command, nil
		}
	}
}

func (p *parser) redirection(command *simpleCommand) error {
	item := p.take()
	next := p.peek(0)
	if next.operator != "" {
		return fmt.Errorf("expected a path after %q at byte %d", item.operator, item.pos+1)
	}
	target := p.take().word
	if next.braces {
		return braceExpansionError(next.pos)
	}
	if item.operator == ">&" && !isLiteral(target, "1") && !isLiteral(target, "2") {
		return fmt.Errorf("redirection \">&\" at byte %d needs descriptor 1 or 2. Use > FILE 2>&1 to send both streams to a file", item.pos+1)
	}
	command.redirects = append(command.redirects, redirect{item.fd, item.operator, target, item.document})
	return nil
}
