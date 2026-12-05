package shell

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// parserSource is the text seen by mvdan/sh. Escaped offsets mark characters
// inserted solely to parse literal heredoc delimiters containing a dollar.
type parserSource struct {
	script  string
	escapes []int
	cr      byte
}

func parseUpstream[T syntax.Node](script string, parse func(*syntax.Parser, *strings.Reader) (T, error)) (parserSource, T, error) {
	source := parserSource{script: script}
	if err := source.preserveCR(); err != nil {
		var zero T
		return source, zero, err
	}
	variant := syntax.LangBash
	for {
		tree, err := parse(syntax.NewParser(syntax.Variant(variant)), strings.NewReader(source.script))
		var parseErr syntax.ParseError
		if !errors.As(err, &parseErr) {
			return source, tree, err
		}
		if variant == syntax.LangBash && parseErr.Text == "invalid var name" {
			// POSIX parses declarations as utility calls and lets export
			// report the status of invalid names at runtime.
			variant = syntax.LangPOSIX
			continue
		}
		// A bare $NAME is a literal delimiter in both Bash and POSIX sh.
		// Let mvdan/sh locate its body as a quoted delimiter, then parse
		// that body using the upstream unquoted-document grammar.
		offset := int(parseErr.Pos.Offset())
		if parseErr.Text != "expansions not allowed in heredoc words" ||
			len(source.escapes) >= maxGroupDepth ||
			!plainDollarDelimiter(source.script, offset) {
			return source, tree, err
		}
		source.script = source.script[:offset] + "\\" + source.script[offset:]
		for i, old := range source.escapes {
			if old >= offset {
				source.escapes[i]++
			}
		}
		source.escapes = append(source.escapes, offset)
		slices.Sort(source.escapes)
	}
}

// sh treats a carriage return as a literal byte, including before a newline.
// mvdan/sh treats it as whitespace and normalizes CRLF. Keeping an unused
// literal byte in its place preserves both shell words and source offsets.
func (s *parserSource) preserveCR() error {
	if !strings.ContainsRune(s.script, '\r') {
		return nil
	}
	for choice := byte(1); choice < ' '; choice++ {
		switch choice {
		case '\t', '\n', '\v', '\f', '\r':
			continue
		}
		if strings.IndexByte(s.script, choice) < 0 {
			s.cr = choice
			s.script = strings.ReplaceAll(s.script, "\r", string(choice))
			return nil
		}
	}
	return fmt.Errorf("shell input contains too many distinct control bytes to preserve carriage returns")
}

func (s parserSource) restoreCR(value string) string {
	if s.cr != 0 {
		return strings.ReplaceAll(value, string(s.cr), "\r")
	}
	return value
}

func plainDollarDelimiter(script string, offset int) bool {
	if offset >= len(script) || script[offset] != '$' {
		return false
	}
	prefix := strings.TrimRight(script[:offset], " \t")
	if !strings.HasSuffix(prefix, "<<") && !strings.HasSuffix(prefix, "<<-") {
		return false
	}
	name := script[offset+1:]
	if end := strings.IndexAny(name, " \t\r\n;|&<>()"); end >= 0 {
		name = name[:end]
	}
	if strings.HasPrefix(name, "{") && strings.HasSuffix(name, "}") {
		name = name[1 : len(name)-1]
	}
	return validName(name)
}

func (s parserSource) escapedDelimiter(pos syntax.Pos) bool {
	_, ok := slices.BinarySearch(s.escapes, int(pos.Offset()))
	return ok
}

func (s parserSource) originalSlice(first, end int) string {
	index, _ := slices.BinarySearch(s.escapes, first)
	if index == len(s.escapes) || s.escapes[index] >= end {
		return s.restoreCR(s.script[first:end])
	}
	var text strings.Builder
	for _, offset := range s.escapes[index:] {
		if offset >= end {
			break
		}
		text.WriteString(s.script[first:offset])
		first = offset + 1
	}
	text.WriteString(s.script[first:end])
	return s.restoreCR(text.String())
}

func (p *astAdapter) expandableDocument(item *syntax.Redirect, depth int) (word, error) {
	if item.Hdoc == nil {
		return word{{}}, nil
	}
	first, end := int(item.Hdoc.Pos().Offset()), int(item.ClosePos.Offset())
	first = strings.LastIndexByte(p.script[:first], '\n') + 1
	end = strings.LastIndexByte(p.script[:end], '\n') + 1
	body := p.originalSlice(first, end)
	line := strings.TrimSuffix(body, "\n")
	backslashes := len(line) - len(strings.TrimRight(line, "\\"))
	if backslashes%2 != 0 {
		return nil, fmt.Errorf("continued line before dollar-spelled here-document delimiter at byte %d. Use a literal name such as END", item.ClosePos.Offset()+1)
	}
	source, parsed, err := parseUpstream(body, func(parser *syntax.Parser, input *strings.Reader) (*syntax.Word, error) {
		return parser.Document(input)
	})
	if err != nil {
		return nil, fmt.Errorf("here-document after byte %d: %w", item.Pos().Offset()+1, err)
	}
	nested := astAdapter{parserSource: source, extended: p.extended, tokens: p.tokens}
	if p.extended && parsed != nil {
		nested.collectDocuments(parsed)
	}
	mode := hereDocWord
	if item.Op == syntax.DashHdoc {
		mode = hereDocTabsWord
	}
	result, err := nested.word(parsed, depth, mode)
	p.tokens = nested.tokens
	return result, err
}
