package shell

import (
	"fmt"
	"regexp"
	"strings"
)

type tokenBudget struct{ used int }

type hereDocument struct {
	delimiter string
	quoted    bool
	trimTabs  bool
	depth     int
	operator  int
	start     int
	end       int
	body      word
}

// The parser reads tokens as needed. That lets a child parser find a command
// substitution's closing parenthesis even when its own syntax has parentheses.
type lexer struct {
	script   string
	pos      int
	budget   *tokenBudget
	previous string
	awaiting *hereDocument
	pending  []*hereDocument
}

func (l *lexer) next(depth int) (token, error) {
	script := l.script
	for l.pos < len(script) {
		switch {
		case script[l.pos] == ' ' || script[l.pos] == '\t':
			l.pos++
		case strings.HasPrefix(script[l.pos:], "\\\n"):
			l.pos += 2
		case script[l.pos] == '#':
			for l.pos < len(script) && script[l.pos] != '\n' {
				l.pos++
			}
		default:
			return l.readToken(depth)
		}
	}
	if l.awaiting != nil {
		return token{}, l.missingDelimiter()
	}
	if len(l.pending) != 0 {
		return token{}, fmt.Errorf("expected a newline and a here-document body")
	}
	return token{operator: endOfInput, pos: l.pos, end: l.pos}, nil
}

func (l *lexer) readToken(depth int) (token, error) {
	if l.budget.used == maxTokens {
		return token{}, fmt.Errorf("shell input exceeds %d tokens", maxTokens)
	}
	l.budget.used++
	item, err := l.scan(depth)
	if err != nil {
		return token{}, err
	}
	l.previous, l.pos = item.operator, item.end
	if l.awaiting != nil {
		if item.operator != "" {
			return token{}, l.missingDelimiter()
		}
		l.awaiting.delimiter, l.awaiting.quoted = hereDelimiter(item.word)
		l.awaiting = nil
	}
	if isHereDocument(item.operator) {
		item.document = &hereDocument{depth: depth, operator: item.pos, trimTabs: item.operator == "<<-"}
		l.awaiting = item.document
		l.pending = append(l.pending, item.document)
	}
	if item.operator == "\n" {
		if err := l.readDocuments(); err != nil {
			return token{}, err
		}
	}
	return item, nil
}

func (l *lexer) scan(depth int) (token, error) {
	script, start := l.script, l.pos
	if err := checkOperatorSyntax(script, start); err != nil {
		return token{}, err
	}
	if l.previous != ">&" || script[start] == '<' || script[start] == '>' {
		fd, operator, end, ok, err := lexRedirect(script, start)
		if err != nil {
			return token{}, err
		}
		if ok {
			return token{operator: operator, pos: start, end: end, fd: fd, redirect: true}, nil
		}
	}
	for _, operator := range []string{"&&", "||", ";;", "\n", ";", "|", "(", ")"} {
		if strings.HasPrefix(script[start:], operator) {
			if operator == "(" && strings.HasPrefix(script[start:], "((") {
				return token{}, arithmeticError(start)
			}
			return token{operator: operator, pos: start, end: start + len(operator)}, nil
		}
	}
	delimiter := l.awaiting != nil
	parsed, end, err := lexWord(script, start, delimiter, l.budget, depth)
	if err != nil {
		return token{}, err
	}
	braces := false
	if !delimiter {
		braces = hasBraceExpansion(parsed)
		parsed, err = markTildes(parsed, false, start)
		if err != nil {
			return token{}, err
		}
	}
	return token{word: parsed, pos: start, end: end, braces: braces}, nil
}

func (l *lexer) missingDelimiter() error {
	return fmt.Errorf("expected a here-document delimiter at byte %d", l.awaiting.operator+1)
}

func (l *lexer) readDocuments() error {
	for _, document := range l.pending {
		document.start = l.pos
		body, end, err := readHereDocument(l.script, l.pos, document.delimiter, document.quoted, document.trimTabs)
		if err != nil {
			return err
		}
		document.end, l.pos = end, end
		if document.quoted {
			document.body = word{{value: body}}
			continue
		}
		document.body, err = parseHereDocument(body, l.budget, document.depth)
		if err != nil {
			return fmt.Errorf("here-document after byte %d: %w", document.operator+1, err)
		}
	}
	l.pending = l.pending[:0]
	return nil
}

func braceExpansionError(pos int) error {
	return fmt.Errorf("brace expansion is unsupported in the word at byte %d. List the alternatives explicitly or quote the braces for literal text", pos+1)
}

// isLiteral reports whether w is the unquoted text s.
func isLiteral(w word, s string) bool {
	value, ok := literalWord(w)
	return ok && value == s
}

// markTildes replaces each unquoted tilde-prefix with a HOME expansion. A
// prefix starts a word or, in an assignment, follows "=" or ":", and ends at
// an unquoted slash, at a ":" in an assignment, or at the end of the word.
func markTildes(w word, assignmentValue bool, pos int) (word, error) {
	var result word
	atPrefix, assigned := !assignmentValue, false
	for index, p := range w {
		if p.quoted || p.variable || p.tilde || p.substitution != nil {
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
		if p.quoted || p.variable || p.substitution != nil {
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
	for _, operator := range []string{";;&", ";&"} {
		if strings.HasPrefix(script[pos:], operator) {
			return fmt.Errorf("case fallthrough %q is unsupported at byte %d. End the case arm with ;;", operator, pos+1)
		}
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

func parseHereDocument(body string, budget *tokenBudget, depth int) (word, error) {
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
			if strings.HasPrefix(body[i:], "$(") {
				child, end, err := parseSubstitution(body, i, budget, depth)
				if err != nil {
					return nil, err
				}
				parts = append(parts, piece{value: body[start:i]}, piece{substitution: child, quoted: true})
				i, start = end, end
				continue
			}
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

func lexWord(script string, i int, delimiter bool, budget *tokenBudget, depth int) (word, int, error) {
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
		if quote == 0 && strings.ContainsRune(" \t\n;|<>()", rune(c)) {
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
			if strings.HasPrefix(script[i:], "$(") {
				child, end, err := parseSubstitution(script, i, budget, depth)
				if err != nil {
					return nil, i, err
				}
				flush()
				result = append(result, piece{substitution: child, quoted: quote != 0})
				i = end
				continue
			}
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
	return fmt.Errorf("backtick command substitution is unsupported at byte %d. Use $(...) or a pipeline", pos+1)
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
