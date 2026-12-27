package shell

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

const (
	maxExpansionBytes = 1 << 20
	maxGlobVisits     = 100_000
)

type field struct {
	value   string
	pattern string
	glob    bool
}

type expansion struct {
	fs                 *vfs.FS
	status             int
	nounset            bool
	bytes              int
	visits             int
	assigned           map[string]string
	positionals        []string
	substitute         func(context.Context, []pipeline, int, map[string]string) (string, int, error)
	step               func(context.Context) error
	didSubstitute      bool
	substitutionStatus int
}

// processID is the value of $$. Each session behaves like a container whose
// shell is process 1, so the value is stable across calls.
const processID = "1"

// unsetError reports an unset parameter while set -u is active.
type unsetError struct{ name string }

func (e unsetError) Error() string { return e.name + ": unbound variable" }

// parameter returns the scalar value of a named or special parameter.
func (e *expansion) parameter(name string) (string, error) {
	value, set := e.lookupParameter(name)
	if !set && e.nounset {
		return "", unsetError{name}
	}
	return value, nil
}

func (e *expansion) lookupParameter(name string) (string, bool) {
	switch {
	case name == "?":
		return strconv.Itoa(e.status), true
	case name == "#":
		return strconv.Itoa(len(e.positionals)), true
	case name == "@":
		// In scalar contexts such as assignments, Bash joins $@ with
		// spaces even when the first character of IFS is different.
		return strings.Join(e.positionals, " "), true
	case name == "*":
		return strings.Join(e.positionals, e.ifsSeparator()), true
	case name == "$":
		return processID, true
	case positionalName(name):
		index, err := strconv.Atoi(name)
		if err == nil && index > 0 && index <= len(e.positionals) {
			return e.positionals[index-1], true
		}
		return "", false
	}
	if value, ok := e.assigned[name]; ok {
		return value, true
	}
	value, ok := e.fs.State.Env[name]
	if !ok && name == "PWD" {
		return e.fs.State.Cwd, true
	}
	return value, ok
}

func (e *expansion) ifs() string {
	if value, ok := e.assigned["IFS"]; ok {
		return value
	}
	if value, ok := e.fs.State.Env["IFS"]; ok {
		return value
	}
	return " \t\n"
}

func (e *expansion) ifsSeparator() string {
	ifs := e.ifs()
	if ifs == "" {
		return ""
	}
	_, width := decodePOSIXRune(ifs, !e.utf8Locale())
	return ifs[:width]
}

func assignment(w word) (string, word, bool) {
	if len(w) == 0 || w[0].quoted || w[0].isExpansion() {
		return "", nil, false
	}
	name, value, ok := strings.Cut(w[0].value, "=")
	if !ok || !validName(name) {
		return "", nil, false
	}
	result := append(word{{value: value}}, w[1:]...)
	return name, result, true
}

func (e *expansion) fields(ctx context.Context, w word, split bool) ([]field, error) {
	return e.expandFields(ctx, w, split, false)
}

func (e *expansion) expandFields(ctx context.Context, w word, split, casePattern bool) ([]field, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var fields []field
	var value, pattern strings.Builder
	ifs := e.ifs()
	byteMode := split && !e.utf8Locale()
	present, glob := false, false
	pendingWhitespace := false
	flush := func(keepEmpty bool) {
		// An explicit empty quote contributes a field even if the next
		// expansion starts or ends with IFS whitespace.
		if present || keepEmpty {
			fields = append(fields, field{value.String(), pattern.String(), glob})
		}
		value.Reset()
		pattern.Reset()
		present, glob = false, false
		pendingWhitespace = false
	}
	appendValue := func(s string, quoted, expanded bool) error {
		e.bytes += len(s) + 1
		if e.bytes > maxExpansionBytes {
			return fmt.Errorf("shell expansion exceeds %d bytes", maxExpansionBytes)
		}
		if quoted || !split || !expanded {
			if pendingWhitespace {
				flush(false)
			}
			present = true
		}
		for remaining, processed := s, 0; remaining != ""; processed++ {
			if processed%4096 == 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			c, width := decodePOSIXRune(remaining, byteMode)
			segment := remaining[:width]
			remaining = remaining[width:]
			if split && expanded && !quoted && strings.Contains(ifs, segment) {
				if c == ' ' || c == '\t' || c == '\n' {
					pendingWhitespace = true
				} else {
					flush(true)
				}
				continue
			}
			if pendingWhitespace {
				flush(false)
			}
			present = true
			value.WriteString(segment)
			// Quoted # and % must stay literal at the start of replacement
			// patterns, where an unquoted byte anchors the match.
			patternAnchor := casePattern && (c == '#' || c == '%')
			if c == '\\' && (!casePattern || quoted) || quoted && (strings.ContainsRune("*?[]-^!", c) || patternAnchor) {
				pattern.WriteByte('\\')
			}
			if !quoted && strings.ContainsRune("*?[", c) {
				glob = true
			}
			pattern.WriteString(segment)
		}
		return nil
	}
	if err := e.expandParts(ctx, w, split, false, false, func(part expandedPart) error {
		if part.startsArgument {
			switch {
			case part.quoted || ifs == "":
				flush(false)
			case strings.ContainsRune(" \t\n", rune(ifs[0])):
				// A whitespace separator can combine with an IFS delimiter
				// at the start of the following argument.
				pendingWhitespace = true
			default:
				// A non-whitespace separator preserves empty fields
				// between adjacent arguments and other delimiters.
				flush(true)
			}
		}
		return appendValue(part.text, part.quoted, part.expanded)
	}); err != nil {
		return nil, err
	}
	flush(!split)
	return fields, nil
}

type expandedPart struct {
	text                             string
	quoted, expanded, startsArgument bool
}

func (p piece) isExpansion() bool {
	return p.variable || p.substitution != nil || p.parameter != nil || p.arithmetic != nil
}

// expandParts keeps quoting and positional argument boundaries until the
// containing word is split. A selected parameter operand contributes its parts
// directly so quotes inside ${NAME:-word} survive unquoted use of the expansion.
func (e *expansion) expandParts(ctx context.Context, w word, split, quoted, operand bool, emit func(expandedPart) error) error {
	for index, p := range w {
		partQuoted := quoted || p.quoted
		if split && p.variable && (p.value == "@" || p.value == "*" && !partQuoted) {
			for i, arg := range e.positionals {
				if err := emit(expandedPart{arg, partQuoted, true, i > 0}); err != nil {
					return err
				}
			}
			continue
		}
		// The lexer marks an opening quote with an empty piece. When the
		// first item in those quotes is $@, only the arguments and any
		// following pieces contribute fields.
		if split && opensQuotedAt(w, index) {
			continue
		}
		if p.parameter != nil {
			if err := e.expandParameter(ctx, p.parameter, split, partQuoted, emit); err != nil {
				return err
			}
			continue
		}
		s, err := e.expandPiece(ctx, p)
		if err != nil {
			return err
		}
		if err := emit(expandedPart{s, partQuoted || p.tilde, operand || p.isExpansion(), false}); err != nil {
			return err
		}
	}
	return nil
}

func opensQuotedAt(w word, i int) bool {
	p := w[i]
	if !p.quoted || p.value != "" || p.isExpansion() || i+1 == len(w) {
		return false
	}
	next := w[i+1]
	return next.quoted && next.variable && next.value == "@"
}

func (e *expansion) expandPiece(ctx context.Context, p piece) (string, error) {
	switch {
	case p.arithmetic != nil:
		return e.expandArithmetic(ctx, p.arithmetic)
	case p.substitution != nil:
		output, status, err := e.substitute(ctx, p.substitution.body, e.status, e.assigned)
		if err != nil {
			return "", err
		}
		e.status, e.substitutionStatus, e.didSubstitute = status, status, true
		return strings.TrimRight(strings.ReplaceAll(output, "\x00", ""), "\n"), nil
	case p.variable:
		return e.parameter(p.value)
	case p.tilde:
		if value, ok := e.assigned["HOME"]; ok {
			return value, nil
		}
		if value, ok := e.fs.State.Env["HOME"]; ok {
			return value, nil
		}
		return "", fmt.Errorf("tilde expansion needs HOME, which is not set. Set HOME=/path first or use an explicit workspace path")
	default:
		return p.value, nil
	}
}

func (e *expansion) words(ctx context.Context, w word) ([]string, error) {
	fields, err := e.fields(ctx, w, true)
	if err != nil {
		return nil, err
	}
	var result []string
	for _, f := range fields {
		if f.glob {
			matches, err := e.glob(ctx, f.pattern)
			if err != nil {
				return nil, err
			}
			if len(matches) > 0 {
				result = append(result, matches...)
				continue
			}
		}
		result = append(result, f.value)
	}
	return result, nil
}

func (e *expansion) glob(ctx context.Context, pattern string) ([]string, error) {
	prefixes := []string{""}
	byteMode := !e.utf8Locale()
	for remaining := pattern; remaining != ""; {
		component := strings.TrimLeft(remaining, "/")
		separator := remaining[:len(remaining)-len(component)]
		if component == "" {
			for i := range prefixes {
				prefixes[i] += separator
			}
			break
		}
		part, tail, directory := strings.Cut(component, "/")
		remaining = ""
		if directory {
			remaining = component[len(component)-len(tail)-1:]
		}
		literal, wildcard := literalPattern(part)
		var matcher *regexp.Regexp
		if wildcard {
			if byteMode {
				part = patternBytes(part)
			}
			// Match whole characters, including when a * is followed by
			// another wildcard. Compile once for all directory entries.
			matcher = compileShellPattern(part)
			if matcher == nil {
				return nil, nil
			}
		}
		var next []string
		for _, prefix := range prefixes {
			e.visits++
			if e.visits > maxGlobVisits {
				return nil, fmt.Errorf("shell glob exceeded %d entries", maxGlobVisits)
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			join := func(name string) string {
				return prefix + separator + name
			}
			if !wildcard {
				candidate := join(literal)
				entry, err := e.fs.Stat(ctx, candidate)
				if err == nil && (!directory || entry.Mode.IsDir()) {
					e.bytes += len(candidate) + 1
					if e.bytes > maxExpansionBytes {
						return nil, fmt.Errorf("shell expansion exceeds %d bytes", maxExpansionBytes)
					}
					next = append(next, candidate)
				} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
					return nil, err
				}
				continue
			}
			dir := prefix
			if dir == "" {
				dir = separator
				if dir == "" {
					dir = "."
				}
			}
			entries, err := e.fs.ReadDir(ctx, dir)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			e.visits += len(entries)
			if e.visits > maxGlobVisits {
				return nil, fmt.Errorf("shell glob exceeded %d entries", maxGlobVisits)
			}
			if strings.HasPrefix(literal, ".") {
				// Like readdir, a pattern with a leading literal dot sees
				// the . and .. entries.
				dots := []scm.Entry{{Name: ".", Mode: fs.ModeDir}, {Name: "..", Mode: fs.ModeDir}}
				entries = append(dots, entries...)
			}
			for _, entry := range entries {
				if directory && !entry.Mode.IsDir() || strings.HasPrefix(entry.Name, ".") && !strings.HasPrefix(literal, ".") {
					continue
				}
				name := entry.Name
				if byteMode {
					name = patternBytes(name)
				}
				if matcher.MatchString(name) {
					candidate := join(entry.Name)
					e.bytes += len(candidate) + 1
					if e.bytes > maxExpansionBytes {
						return nil, fmt.Errorf("shell expansion exceeds %d bytes", maxExpansionBytes)
					}
					next = append(next, candidate)
				}
			}
		}
		prefixes = next
	}
	sort.Strings(prefixes)
	return prefixes, nil
}

// Git wildcards and C-locale shell patterns operate on bytes. A private-use
// rune per non-ASCII byte keeps wildcard width, character classes and case
// conversions byte-oriented, even when the input contains valid UTF-8.
func patternBytes(value string) string {
	for i := range len(value) {
		if value[i] < utf8.RuneSelf {
			continue
		}
		var escaped strings.Builder
		escaped.Grow(len(value))
		escaped.WriteString(value[:i])
		for _, b := range []byte(value[i:]) {
			if b < utf8.RuneSelf {
				escaped.WriteByte(b)
			} else {
				escaped.WriteRune(0xE000 + rune(b))
			}
		}
		return escaped.String()
	}
	return value
}

func literalPattern(pattern string) (string, bool) {
	var literal strings.Builder
	wildcard := false
	for i := 0; i < len(pattern); i++ {
		if pattern[i] == '\\' && i+1 < len(pattern) {
			i++
		} else if strings.ContainsRune("*?[", rune(pattern[i])) {
			wildcard = true
		}
		literal.WriteByte(pattern[i])
	}
	return literal.String(), wildcard
}

func shellPattern(pattern string) string {
	var result strings.Builder
	inClass, first := false, false
	bracketsPossible := true
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch {
		case c == '\\' && i+1 < len(pattern):
			result.WriteByte(c)
			i++
			result.WriteByte(pattern[i])
			first = false
		case c == '[' && !inClass:
			// An unclosed [ is literal. Wildcards after it still match.
			// Stop looking for a closing bracket after the first miss
			// to avoid rescanning a long run of unmatched brackets.
			start := i + 1
			negated := start < len(pattern) && (pattern[start] == '!' || pattern[start] == '^')
			if negated {
				start++
			}
			if start < len(pattern) && pattern[start] == ']' {
				start++ // A leading ] belongs to the class.
			}
			if !bracketsPossible || caseClassEnd(pattern, start) < 0 {
				bracketsPossible = false
				result.WriteString("\\[")
				continue
			}
			result.WriteByte(c)
			inClass, first = true, true
			if negated {
				i++
				result.WriteByte('^')
			}
		default:
			// In C and C.UTF-8 a single-character collating symbol
			// or equivalence class represents just that character.
			if inClass && c == '[' && i+4 < len(pattern) && (pattern[i+1] == '=' || pattern[i+1] == '.') {
				r, width := utf8.DecodeRuneInString(pattern[i+2:])
				end := i + 2 + width
				if end+1 < len(pattern) && pattern[end] == pattern[i+1] && pattern[end+1] == ']' {
					if strings.ContainsRune("\\]-^[", r) {
						result.WriteByte('\\')
					}
					result.WriteString(pattern[i+2 : end])
					i = end + 1
					first = false
					continue
				}
			}
			if inClass && c == '[' && strings.HasPrefix(pattern[i:], "[:") {
				// Character class names have at most six bytes. Limit the
				// search so a malformed class cannot repeatedly scan a large
				// expanded pattern.
				if end := strings.Index(pattern[i+2:min(i+10, len(pattern))], ":]"); end >= 0 {
					nameEnd := i + 2 + end
					if ranges, ok := characterClasses[pattern[i+2:nameEnd]]; ok {
						result.WriteString(ranges)
						i = nameEnd + 1
						first = false
						continue
					}
				}
			}
			if inClass && (first && c == ']' || c == '-' && (first || i+1 < len(pattern) && pattern[i+1] == ']')) {
				result.WriteByte('\\')
			} else if c == ']' {
				inClass = false
			}
			result.WriteByte(c)
			first = false
		}
	}
	return result.String()
}

var characterClasses = map[string]string{
	"alnum":  "A-Za-z0-9",
	"alpha":  "A-Za-z",
	"blank":  " \t",
	"cntrl":  "\x00-\x1f\x7f",
	"digit":  "0-9",
	"graph":  "!-~",
	"lower":  "a-z",
	"print":  " -~",
	"punct":  "!-/:-@[-`{-~",
	"space":  " \t\n\r\v\f",
	"upper":  "A-Z",
	"xdigit": "0-9A-Fa-f",
}
