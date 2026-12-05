package shell

import (
	"fmt"
	"regexp"
	"strings"
)

const (
	maxScriptBytes = 64 << 10
	maxTokens      = 4096
)

type piece struct {
	value    string
	variable bool
	quoted   bool
	tilde    bool // an unquoted tilde-prefix, which expands to HOME
}

type word []piece

type token struct {
	operator string
	word     word
	pos      int
	body     word
	fd       int  // the descriptor a redirection operator applies to
	redirect bool // operator is a redirection
	braces   bool // the word has an unquoted brace expansion
}

type redirect struct {
	fd       int
	operator string // <, <<, <<-, >, >>, or >& (descriptor duplication)
	target   word
	body     word
}

// simpleCommand is a simple command, or a brace group when group is non-nil.
// A group's redirections apply to every command inside it. When the command
// name is the declaration utility export, declarations marks the operands
// that are expanded as assignments.
type simpleCommand struct {
	words        []word
	redirects    []redirect
	group        []pipeline
	declarations map[int]bool
}

type pipeline struct {
	connector string
	commands  []simpleCommand
}

const maxGroupDepth = 64

type parser struct {
	tokens []token
	i      int
	depth  int
}

func parse(script string) ([]pipeline, error) {
	tokens, err := lex(script)
	if err != nil {
		return nil, err
	}
	p := parser{tokens: tokens}
	return p.list(-1)
}

// list parses and-or lists up to the end of input or, inside a brace group
// opened at byte open, up to the closing brace in command position.
func (p *parser) list(open int) ([]pipeline, error) {
	var result []pipeline
	connector := ";"
	for {
		p.i = skipNewlines(p.tokens, p.i)
		if p.i == len(p.tokens) {
			if open >= 0 {
				return nil, fmt.Errorf("expected \"}\" to close the brace group at byte %d", open+1)
			}
			break
		}
		if open >= 0 && p.closingBrace() {
			break
		}
		current, err := p.pipeline(connector)
		if err != nil {
			return nil, err
		}
		result = append(result, current)
		if p.i == len(p.tokens) {
			continue
		}
		connector = p.tokens[p.i].operator
		p.i = skipNewlines(p.tokens, p.i+1)
		if (connector == "&&" || connector == "||") && (p.i == len(p.tokens) || open >= 0 && p.closingBrace()) {
			return nil, fmt.Errorf("expected a command after %q", connector)
		}
	}
	if open >= 0 && len(result) == 0 {
		return nil, fmt.Errorf("expected a command inside the brace group at byte %d", open+1)
	}
	return result, nil
}

func (p *parser) pipeline(connector string) (pipeline, error) {
	current := pipeline{connector: connector}
	for {
		command, err := p.command()
		if err != nil {
			return pipeline{}, err
		}
		current.commands = append(current.commands, command)
		if p.i == len(p.tokens) || p.tokens[p.i].operator != "|" {
			return current, nil
		}
		p.i = skipNewlines(p.tokens, p.i+1)
	}
}

// reservedWord reports whether the current token is the unquoted word w.
func (p *parser) reservedWord(w string) bool {
	if p.i == len(p.tokens) || p.tokens[p.i].operator != "" {
		return false
	}
	return isLiteral(p.tokens[p.i].word, w)
}

func (p *parser) closingBrace() bool { return p.reservedWord("}") }

func (p *parser) command() (simpleCommand, error) {
	var command simpleCommand
	if p.i < len(p.tokens) && p.tokens[p.i].operator == "" {
		item := p.tokens[p.i]
		switch {
		case p.reservedWord("{"):
			if p.depth == maxGroupDepth {
				return command, fmt.Errorf("brace groups are nested more than %d deep at byte %d", maxGroupDepth, item.pos+1)
			}
			p.depth++
			p.i++
			body, err := p.list(item.pos)
			if err != nil {
				return command, err
			}
			p.depth--
			p.i++ // the closing brace
			command.group = body
			for p.i < len(p.tokens) && p.tokens[p.i].redirect {
				if err := p.redirection(&command); err != nil {
					return command, err
				}
			}
			if p.i < len(p.tokens) && p.tokens[p.i].operator == "" {
				return command, fmt.Errorf("unexpected word after a brace group at byte %d. Put ; or a newline after \"}\"", p.tokens[p.i].pos+1)
			}
			return command, nil
		case p.closingBrace():
			return command, fmt.Errorf("unexpected \"}\" at byte %d without an open brace group", item.pos+1)
		}
		if err := checkCommandSyntax(item.word, item.pos); err != nil {
			return command, err
		}
	}
	assignmentsAllowed, declaration := true, false
	for p.i < len(p.tokens) {
		item := p.tokens[p.i]
		switch {
		case item.operator == "":
			// Assignments, including the assignment operands of export,
			// get tilde expansion after "=" and ":" but no brace expansion.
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
			p.i++
		case item.redirect:
			if err := p.redirection(&command); err != nil {
				return command, err
			}
		default:
			if len(command.words) == 0 && len(command.redirects) == 0 {
				return command, fmt.Errorf("expected a command before %q at byte %d", item.operator, item.pos+1)
			}
			return command, nil
		}
	}
	if len(command.words) == 0 && len(command.redirects) == 0 {
		return command, fmt.Errorf("expected a command at end of input")
	}
	return command, nil
}

func (p *parser) redirection(command *simpleCommand) error {
	item := p.tokens[p.i]
	if p.i+1 >= len(p.tokens) || p.tokens[p.i+1].operator != "" {
		return fmt.Errorf("expected a path after %q at byte %d", item.operator, item.pos+1)
	}
	target := p.tokens[p.i+1].word
	if p.tokens[p.i+1].braces {
		return braceExpansionError(p.tokens[p.i+1].pos)
	}
	if item.operator == ">&" {
		if len(target) != 1 || target[0].quoted || target[0].variable || (target[0].value != "1" && target[0].value != "2") {
			return fmt.Errorf("redirection \">&\" at byte %d needs descriptor 1 or 2. Use > FILE 2>&1 to send both streams to a file", item.pos+1)
		}
	}
	command.redirects = append(command.redirects, redirect{item.fd, item.operator, target, item.body})
	p.i += 2
	return nil
}

func skipNewlines(tokens []token, i int) int {
	for i < len(tokens) && tokens[i].operator == "\n" {
		i++
	}
	return i
}

func lex(script string) ([]token, error) {
	if len(script) > maxScriptBytes || strings.IndexByte(script, 0) >= 0 {
		return nil, fmt.Errorf("shell input exceeds %d bytes or contains a NUL byte", maxScriptBytes)
	}
	var tokens []token
	var hereDocuments []int
	for i := 0; i < len(script); {
		if len(tokens) == maxTokens {
			return nil, fmt.Errorf("shell input exceeds %d tokens", maxTokens)
		}
		if script[i] == ' ' || script[i] == '\t' {
			i++
			continue
		}
		if strings.HasPrefix(script[i:], "\\\n") {
			i += 2
			continue
		}
		if script[i] == '#' {
			for i < len(script) && script[i] != '\n' {
				i++
			}
			continue
		}
		if err := checkOperatorSyntax(script, i); err != nil {
			return nil, err
		}
		duplicateTarget := len(tokens) > 0 && tokens[len(tokens)-1].operator == ">&"
		if !duplicateTarget {
			fd, operator, next, ok, err := lexRedirect(script, i)
			if err != nil {
				return nil, err
			}
			if ok {
				tokens = append(tokens, token{operator: operator, pos: i, fd: fd, redirect: true})
				if isHereDocument(operator) {
					hereDocuments = append(hereDocuments, len(tokens)-1)
				}
				i = next
				continue
			}
		}
		matched := false
		for _, operator := range []string{"&&", "||", "\n", ";", "|"} {
			if strings.HasPrefix(script[i:], operator) {
				tokens = append(tokens, token{operator: operator, pos: i})
				i += len(operator)
				if operator == "\n" {
					for _, index := range hereDocuments {
						if tokens[index+1].operator != "" {
							return nil, fmt.Errorf("expected a here-document delimiter at byte %d", tokens[index].pos+1)
						}
						delimiter, quoted := hereDelimiter(tokens[index+1].word)
						body, end, err := readHereDocument(script, i, delimiter, quoted, tokens[index].operator == "<<-")
						if err != nil {
							return nil, err
						}
						if quoted {
							tokens[index].body = word{{value: body}}
						} else {
							parts, err := parseHereDocument(body)
							if err != nil {
								return nil, fmt.Errorf("here-document after byte %d: %w", tokens[index].pos+1, err)
							}
							tokens[index].body = parts
						}
						i = end
					}
					hereDocuments = hereDocuments[:0]
				}
				matched = true
				break
			}
		}
		if matched {
			continue
		}
		delimiter := len(tokens) > 0 && isHereDocument(tokens[len(tokens)-1].operator)
		parsed, next, err := lexWord(script, i, delimiter)
		if err != nil {
			return nil, err
		}
		braces := false
		if !delimiter {
			// The parser rejects brace expansion except in assignments.
			braces = hasBraceExpansion(parsed)
			if parsed, err = markTildes(parsed, false, i); err != nil {
				return nil, err
			}
			// Report compound syntax by its keyword before a later byte of
			// the same construct, such as ")" in a case clause, fails.
			if commandStart(tokens) {
				if err := checkCommandSyntax(parsed, i); err != nil {
					return nil, err
				}
			}
		}
		tokens = append(tokens, token{word: parsed, pos: i, braces: braces})
		i = next
	}
	if len(hereDocuments) > 0 {
		return nil, fmt.Errorf("expected a newline and a here-document body")
	}
	return tokens, nil
}

func braceExpansionError(pos int) error {
	return fmt.Errorf("brace expansion is unsupported in the word at byte %d. List the alternatives explicitly or quote the braces for literal text", pos+1)
}

// isLiteral reports whether w is the unquoted text s.
func isLiteral(w word, s string) bool {
	return len(w) == 1 && !w[0].quoted && !w[0].variable && !w[0].tilde && w[0].value == s
}

// markTildes replaces each unquoted tilde-prefix with a HOME expansion. A
// prefix starts a word or, in an assignment, follows "=" or ":", and ends at
// an unquoted slash, at a ":" in an assignment, or at the end of the word.
func markTildes(w word, assignmentValue bool, pos int) (word, error) {
	var result word
	atPrefix, assigned := !assignmentValue, false
	for index, p := range w {
		if p.quoted || p.variable || p.tilde {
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
					end < len(p.value) && (p.value[end] == '/' || assignmentValue && p.value[end] == ':') {
					if end > i+1 {
						return nil, tildeExpansionError(p.value[i:end], pos)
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
			atPrefix = assignmentValue && (c == ':' && assigned || c == '=' && !assigned)
			assigned = assigned || c == '='
		}
		if start < len(p.value) || len(p.value) == 0 {
			result = append(result, piece{value: p.value[start:]})
		}
	}
	return result, nil
}

func isTildeNameByte(c byte) bool {
	return nameByte(c) || c == '-' || c == '+' || c == '.'
}

func tildeExpansionError(prefix string, pos int) error {
	return fmt.Errorf("tilde expansion of %q is unsupported in the word at byte %d. Only ~ and ~/PATH expand, using HOME; use an explicit workspace path or quote the tilde for literal text", prefix, pos+1)
}

var braceRange = regexp.MustCompile(`^(?:-?[0-9]+\.\.-?[0-9]+|[a-zA-Z]\.\.[a-zA-Z])(?:\.\.-?[0-9]+)?$`)

func hasBraceExpansion(w word) bool {
	type brace struct {
		pieceIndex, start int
		comma             bool
	}
	var open []brace
	for index, p := range w {
		if p.quoted || p.variable {
			continue
		}
		for i := 0; i < len(p.value); i++ {
			switch p.value[i] {
			case '{':
				open = append(open, brace{pieceIndex: index, start: i + 1})
			case ',':
				if len(open) > 0 {
					open[len(open)-1].comma = true
				}
			case '}':
				if len(open) > 0 {
					current := open[len(open)-1]
					open = open[:len(open)-1]
					if current.comma || current.pieceIndex == index && braceRange.MatchString(p.value[current.start:i]) {
						return true
					}
				}
			}
		}
	}
	return false
}

// commandStart reports whether the next word is in command position: at the
// start, after a separator, or after the "{" that opens a brace group.
func commandStart(tokens []token) bool {
	if len(tokens) == 0 {
		return true
	}
	last := tokens[len(tokens)-1]
	if last.operator != "" {
		return isCommandSeparator(last.operator)
	}
	w := last.word
	return len(w) == 1 && !w[0].quoted && !w[0].variable && !w[0].tilde && w[0].value == "{" &&
		(len(tokens) == 1 || commandStart(tokens[:len(tokens)-1]))
}

func isCommandSeparator(operator string) bool {
	switch operator {
	case "\n", ";", "&&", "||", "|":
		return true
	default:
		return false
	}
}

func checkCommandSyntax(w word, pos int) error {
	if len(w) != 1 || w[0].quoted || w[0].variable {
		return nil
	}
	switch keyword := w[0].value; keyword {
	case "if", "then", "elif", "else", "fi", "for", "while", "until", "do", "done", "case", "esac", "select":
		return fmt.Errorf("compound shell syntax %q is unsupported at byte %d. Use separate commands, &&, or ||", keyword, pos+1)
	case "function":
		return fmt.Errorf("shell functions are unsupported at byte %d. Use separate commands or a brace group { ...; }", pos+1)
	case "!":
		return fmt.Errorf("shell negation is unsupported at byte %d. Use || to handle a failed command", pos+1)
	case "[[", "]]":
		return fmt.Errorf("extended shell tests are unsupported at byte %d. Use a command that reports the condition through its exit status", pos+1)
	case "coproc":
		return fmt.Errorf("shell coprocesses are unsupported at byte %d. Use a pipeline", pos+1)
	default:
		return nil
	}
}

func checkOperatorSyntax(script string, pos int) error {
	for _, operator := range []string{"&>>", "&>"} {
		if strings.HasPrefix(script[pos:], operator) {
			return redirectSyntaxError(operator, pos)
		}
	}
	for _, operator := range []string{"<(", ">("} {
		if strings.HasPrefix(script[pos:], operator) {
			return fmt.Errorf("process substitution is unsupported at byte %d. Use a pipeline or redirect through a workspace file", pos+1)
		}
	}
	if strings.HasPrefix(script[pos:], "|&") {
		return fmt.Errorf("piping stderr is unsupported at byte %d. Redirect stderr with 2> or 2>> and then read the file", pos+1)
	}
	if strings.HasPrefix(script[pos:], ";;") || strings.HasPrefix(script[pos:], ";&") {
		return fmt.Errorf("case clause separators are unsupported at byte %d. Use separate commands, &&, or ||", pos+1)
	}
	return nil
}

func redirectSyntaxError(operator string, pos int) error {
	return fmt.Errorf("redirection %q is unsupported at byte %d. Use <, <<, >, >>, 2>, 2>>, 2>&1, or >&2 (descriptors 0, 1, and 2 only)", operator, pos+1)
}

// lexRedirect reads a redirection operator with an optional descriptor
// number. Only standard input, output and error can be redirected.
func lexRedirect(script string, i int) (fd int, operator string, next int, ok bool, err error) {
	start := i
	for i < len(script) && script[i] >= '0' && script[i] <= '9' {
		i++
	}
	if i == len(script) || script[i] != '<' && script[i] != '>' {
		return 0, "", start, false, nil
	}
	number := script[start:i]
	for _, candidate := range []string{"<<<", "<<-", "<<", "<>", "<&", "<", ">>", ">&", ">|", ">"} {
		if strings.HasPrefix(script[i:], candidate) {
			operator = candidate
			break
		}
	}
	next = i + len(operator)
	spelled := script[start:next]
	switch operator {
	case "<<<", "<>", "<&", ">|":
		return 0, "", start, false, redirectSyntaxError(spelled, start)
	}
	fd = 1
	if operator[0] == '<' {
		fd = 0
	}
	if number != "" {
		if len(number) > 1 || number[0] > '2' {
			return 0, "", start, false, redirectSyntaxError(script[start:i+1], start)
		}
		fd = int(number[0] - '0')
		if (fd == 0) != (operator[0] == '<') {
			return 0, "", start, false, redirectSyntaxError(spelled, start)
		}
	}
	return fd, operator, next, true, nil
}

func isHereDocument(operator string) bool { return operator == "<<" || operator == "<<-" }

func hereDelimiter(w word) (string, bool) {
	var delimiter strings.Builder
	quoted := false
	for _, p := range w {
		delimiter.WriteString(p.value)
		quoted = quoted || p.quoted
	}
	return delimiter.String(), quoted
}

func readHereDocument(script string, start int, delimiter string, quoted, trimTabs bool) (string, int, error) {
	var body, logicalLine strings.Builder
	for start < len(script) {
		fragment, rest, newline := strings.Cut(script[start:], "\n")
		start = len(script) - len(rest)
		if !quoted && newline {
			trailing := len(fragment) - len(strings.TrimRight(fragment, "\\"))
			if trailing%2 != 0 {
				logicalLine.WriteString(fragment[:len(fragment)-1])
				continue
			}
		}
		logicalLine.WriteString(fragment)
		line := logicalLine.String()
		if trimTabs {
			line = strings.TrimLeft(line, "\t")
		}
		if line == delimiter {
			return body.String(), start, nil
		}
		if !newline {
			break
		}
		body.WriteString(line)
		body.WriteByte('\n')
		logicalLine.Reset()
	}
	return "", 0, fmt.Errorf("missing here-document delimiter %q", delimiter)
}

func parseHereDocument(body string) (word, error) {
	var parts word
	start := 0
	for i := 0; i < len(body); {
		switch body[i] {
		case '\\':
			if i+1 < len(body) && strings.ContainsRune("$`\\\n", rune(body[i+1])) {
				parts = append(parts, piece{value: body[start:i]})
				if body[i+1] != '\n' {
					parts = append(parts, piece{value: body[i+1 : i+2]})
				}
				i += 2
				start = i
				continue
			}
		case '$':
			name, end, err := variable(body, i)
			if err != nil {
				return nil, err
			}
			if name != "" {
				parts = append(parts, piece{value: body[start:i]}, piece{value: name, variable: true})
				i, start = end, end
				continue
			}
		case '`':
			return nil, commandSubstitutionError(i)
		}
		i++
	}
	return append(parts, piece{value: body[start:]}), nil
}

func lexWord(script string, i int, delimiter bool) (word, int, error) {
	var result word
	var quote byte
	var literal strings.Builder
	flush := func() {
		if literal.Len() > 0 {
			result = append(result, piece{value: literal.String(), quoted: quote != 0})
			literal.Reset()
		}
	}
	for i < len(script) {
		c := script[i]
		if quote == 0 && strings.ContainsRune(" \t\n;|<>", rune(c)) {
			break
		}
		switch {
		case c == quote:
			flush()
			quote = 0
			i++
		case quote == '\'':
			literal.WriteByte(c)
			i++
		case quote == 0 && (c == '\'' || c == '"'):
			flush()
			quote = c
			result = append(result, piece{quoted: true})
			i++
		case c == '\\':
			if i+1 == len(script) {
				return nil, i, fmt.Errorf("unfinished escape at byte %d", i+1)
			}
			next := script[i+1]
			if quote == '"' && !strings.ContainsRune("$`\"\\\n", rune(next)) {
				literal.WriteByte(c)
				i++
				continue
			}
			if next != '\n' {
				flush()
				// Group adjacent UTF-8 bytes in the same escaped fragment so
				// wildcard quoting can preserve the escaped rune.
				end := i + 2
				for end < len(script) && script[end]&0xc0 == 0x80 {
					end++
				}
				result = append(result, piece{value: script[i+1 : end], quoted: true})
				i = end
				continue
			}
			i += 2
		case c == '$' && !delimiter:
			if quote == 0 && i+1 < len(script) && (script[i+1] == '\'' || script[i+1] == '"') {
				return nil, i, fmt.Errorf("dollar-quoted strings are unsupported at byte %d. Use single quotes or double quotes", i+1)
			}
			name, end, err := variable(script, i)
			if err != nil {
				return nil, i, err
			}
			if name == "" {
				literal.WriteByte(c)
			} else {
				flush()
				result = append(result, piece{value: name, variable: true, quoted: quote != 0})
			}
			i = end
		case c == '`':
			return nil, i, commandSubstitutionError(i)
		case quote == 0 && c == '&':
			if strings.HasPrefix(script[i:], "&&") {
				flush()
				return result, i, nil
			}
			if err := checkOperatorSyntax(script, i); err != nil {
				return nil, i, err
			}
			return nil, i, fmt.Errorf("background commands are unsupported at byte %d. Use ; or && to run commands in sequence", i+1)
		case quote == 0 && (c == '(' || c == ')'):
			if strings.HasPrefix(script[i:], "((") {
				return nil, i, arithmeticError(i)
			}
			return nil, i, fmt.Errorf("shell grouping and functions are unsupported at byte %d. Use separate commands or pipelines", i+1)
		default:
			literal.WriteByte(c)
			i++
		}
	}
	if quote != 0 {
		return nil, i, fmt.Errorf("unclosed quote")
	}
	flush()
	return result, i, nil
}

func variable(script string, start int) (string, int, error) {
	i := start + 1
	if i == len(script) {
		return "", i, nil
	}
	switch script[i] {
	case '(':
		if strings.HasPrefix(script[i:], "((") {
			return "", i, arithmeticError(start)
		}
		return "", i, commandSubstitutionError(start)
	case '[':
		return "", i, arithmeticError(start)
	case '0', '!', '-':
		return "", i, fmt.Errorf("special parameter %q is unsupported at byte %d. Use a named variable, $? for the last status, or $$", script[start:i+1], start+1)
	case '1', '2', '3', '4', '5', '6', '7', '8', '9', '?', '@', '*', '#', '$':
		return script[i : i+1], i + 1, nil
	case '{':
		end := strings.IndexByte(script[i+1:], '}')
		if end >= 0 {
			end += i + 1
			name := script[i+1 : end]
			if validName(name) || positionalName(name) || len(name) == 1 && strings.Contains("?@*#$", name) {
				return name, end + 1, nil
			}
		}
		return "", i, fmt.Errorf("unsupported parameter expansion at byte %d. Use $NAME, ${NAME}, $?, $#, $@, or $1", start+1)
	}
	if !nameStart(script[i]) {
		return "", i, nil
	}
	for i++; i < len(script) && nameByte(script[i]); i++ {
	}
	return script[start+1 : i], i, nil
}

func commandSubstitutionError(pos int) error {
	return fmt.Errorf("command substitution is unsupported at byte %d. Use a pipeline or redirect through a workspace file", pos+1)
}

func arithmeticError(pos int) error {
	return fmt.Errorf("shell arithmetic and arithmetic substitution are unsupported at byte %d. Compute the value separately and use a literal or named variable", pos+1)
}

// positionalName reports a positional parameter such as 1 or 10.
func positionalName(name string) bool {
	return name != "" && name != "0" && strings.Trim(name, "0123456789") == ""
}

func validName(name string) bool {
	if len(name) == 0 || !nameStart(name[0]) {
		return false
	}
	for i := 1; i < len(name); i++ {
		if !nameByte(name[i]) {
			return false
		}
	}
	return true
}

func nameStart(c byte) bool { return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func nameByte(c byte) bool  { return nameStart(c) || c >= '0' && c <= '9' }
