package shell

import (
	"fmt"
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
	body     string
}

type redirect struct {
	operator string
	target   word
	body     string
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
			for i < len(tokens) {
				item := tokens[i]
				switch item.operator {
				case "":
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
						tokens[index].body = body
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
		tokens = append(tokens, token{word: parsed, pos: i})
		i = next
	}
	if len(hereDocuments) > 0 {
		return nil, fmt.Errorf("expected a newline and a here-document body")
	}
	return tokens, nil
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
		case c == '`' || (quote == 0 && strings.ContainsRune("&()", rune(c))):
			if c == '&' && strings.HasPrefix(script[i:], "&&") {
				flush()
				return result, i, nil
			}
			return nil, i, fmt.Errorf("unsupported shell syntax %q at byte %d", c, i+1)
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
		return "", i, fmt.Errorf("command and arithmetic substitution are unsupported at byte %d", start+1)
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
		return "", i, fmt.Errorf("unsupported parameter expansion at byte %d", start+1)
	}
	if !nameStart(script[i]) {
		return "", i, nil
	}
	for i++; i < len(script) && nameByte(script[i]); i++ {
	}
	return script[start+1 : i], i, nil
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
