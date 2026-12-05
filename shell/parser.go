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
}

type word []piece

type token struct {
	operator string
	word     word
	pos      int
	body     word
}

type redirect struct {
	operator string
	target   word
	body     word
}

type simpleCommand struct {
	words     []word
	redirects []redirect
}

type pipeline struct {
	connector string
	commands  []simpleCommand
}

func parse(script string) ([]pipeline, error) {
	tokens, err := lex(script)
	if err != nil {
		return nil, err
	}
	var result []pipeline
	connector := ";"
	for i := 0; i < len(tokens); {
		if tokens[i].operator == "\n" {
			i++
			continue
		}
		current := pipeline{connector: connector}
		for {
			var command simpleCommand
			assignmentsAllowed := true
			for i < len(tokens) {
				item := tokens[i]
				switch item.operator {
				case "":
					if assignmentsAllowed {
						_, value, assigned := assignment(item.word)
						assignmentsAllowed = assigned
						if assigned && hasTildePrefix(value, true) {
							return nil, tildeExpansionError(item.pos)
						}
					}
					command.words = append(command.words, item.word)
					i++
				case "<", "<<", "<<-", ">", ">>", "2>", "2>>":
					if i+1 >= len(tokens) || tokens[i+1].operator != "" {
						return nil, fmt.Errorf("expected a path after %q at byte %d", item.operator, item.pos+1)
					}
					command.redirects = append(command.redirects, redirect{item.operator, tokens[i+1].word, item.body})
					i += 2
				default:
					goto commandDone
				}
			}
		commandDone:
			if len(command.words) == 0 && len(command.redirects) == 0 {
				if i < len(tokens) {
					return nil, fmt.Errorf("expected a command before %q at byte %d", tokens[i].operator, tokens[i].pos+1)
				}
				return nil, fmt.Errorf("expected a command at end of input")
			}
			current.commands = append(current.commands, command)
			if i == len(tokens) || tokens[i].operator != "|" {
				break
			}
			i = skipNewlines(tokens, i+1)
		}
		result = append(result, current)
		if i == len(tokens) {
			break
		}
		connector = tokens[i].operator
		i = skipNewlines(tokens, i+1)
		if i == len(tokens) && (connector == "&&" || connector == "||") {
			return nil, fmt.Errorf("expected a command after %q", connector)
		}
	}
	return result, nil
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
		matched := false
		for _, operator := range []string{"2>>", "2>", "&&", "||", ">>", "\n", ";", "|", "<<-", "<<", "<", ">"} {
			if strings.HasPrefix(script[i:], operator) {
				tokens = append(tokens, token{operator: operator, pos: i})
				i += len(operator)
				if isHereDocument(operator) {
					hereDocuments = append(hereDocuments, len(tokens)-1)
				}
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
		if !delimiter {
			if hasTildePrefix(parsed, false) {
				return nil, tildeExpansionError(i)
			}
			if hasBraceExpansion(parsed) {
				return nil, fmt.Errorf("brace expansion is unsupported in the word at byte %d. List the alternatives explicitly or quote the braces for literal text", i+1)
			}
		}
		if !delimiter && (len(tokens) == 0 || isCommandSeparator(tokens[len(tokens)-1].operator)) {
			if err := checkCommandSyntax(parsed, i); err != nil {
				return nil, err
			}
		}
		if next < len(script) && (script[next] == '<' || script[next] == '>') && len(parsed) == 1 &&
			!parsed[0].quoted && !parsed[0].variable && strings.Trim(parsed[0].value, "0123456789") == "" {
			return nil, redirectSyntaxError(parsed[0].value+script[next:next+1], i)
		}
		tokens = append(tokens, token{word: parsed, pos: i})
		i = next
	}
	if len(hereDocuments) > 0 {
		return nil, fmt.Errorf("expected a newline and a here-document body")
	}
	return tokens, nil
}

func hasTildePrefix(w word, assignmentValue bool) bool {
	atPrefix := true
	for index, p := range w {
		if p.quoted || p.variable {
			atPrefix = false
			continue
		}
		for i := 0; i < len(p.value); i++ {
			c := p.value[i]
			if atPrefix && c == '~' {
				end := i + 1
				for end < len(p.value) && isTildeNameByte(p.value[end]) {
					end++
				}
				if end == len(p.value) && index == len(w)-1 ||
					end < len(p.value) && (p.value[end] == '/' || assignmentValue && p.value[end] == ':') {
					return true
				}
			}
			atPrefix = assignmentValue && c == ':'
		}
	}
	return false
}

func isTildeNameByte(c byte) bool {
	return nameByte(c) || c == '-' || c == '+' || c == '.'
}

func tildeExpansionError(pos int) error {
	return fmt.Errorf("tilde expansion is unsupported in the word at byte %d. Use an explicit workspace path or quote the tilde for literal text", pos+1)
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
	case "{", "}", "function":
		return fmt.Errorf("shell grouping and functions are unsupported at byte %d. Use separate commands or pipelines", pos+1)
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
	for _, operator := range []string{"&>>", "&>", "<<<", "2>&", "2>|", ">&", "<&", "<>", ">|"} {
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
	return fmt.Errorf("redirection %q is unsupported at byte %d. Use <, <<, >, >>, 2>, or 2>>", operator, pos+1)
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
	case '0', '1', '2', '3', '4', '5', '6', '7', '8', '9', '@', '*', '#', '$', '!', '-':
		return "", i, fmt.Errorf("special parameter %q is unsupported at byte %d. Use a named variable or $? for the last status", script[start:i+1], start+1)
	case '?':
		return "?", i + 1, nil
	case '{':
		end := strings.IndexByte(script[i+1:], '}')
		if end >= 0 {
			end += i + 1
			name := script[i+1 : end]
			if validName(name) || name == "?" {
				return name, end + 1, nil
			}
		}
		return "", i, fmt.Errorf("unsupported parameter expansion at byte %d. Use $NAME, ${NAME}, or $?", start+1)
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
