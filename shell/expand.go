package shell

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strconv"
	"strings"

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
	fs       *vfs.FS
	status   int
	nounset  bool
	bytes    int
	visits   int
	assigned map[string]string
}

// processID is the value of $$. Each session behaves like a container whose
// shell is process 1, so the value is stable across calls.
const processID = "1"

// unsetError reports an unset parameter while set -u is active.
type unsetError struct{ name string }

func (e unsetError) Error() string { return e.name + ": parameter not set" }

// parameter returns the value of a named or special parameter. A script has
// no positional parameters, so $1 and above are unset and $# is 0.
func (e *expansion) parameter(name string) (string, error) {
	switch {
	case name == "?":
		return strconv.Itoa(e.status), nil
	case name == "#":
		return "0", nil
	case name == "@" || name == "*":
		return "", nil
	case name == "$":
		return processID, nil
	case name == "PWD":
		return e.fs.State.Cwd, nil
	}
	if value, ok := e.assigned[name]; ok {
		return value, nil
	}
	value, ok := e.fs.State.Env[name]
	if !ok && e.nounset {
		return "", unsetError{name}
	}
	return value, nil
}

// emptyQuotedAt reports a word such as "$@" that expands to no fields when
// there are no positional parameters. Each quoted $@ follows the empty piece
// that opens its quotes; any other piece keeps a field.
func emptyQuotedAt(w word) bool {
	at, opened := 0, 0
	for _, p := range w {
		switch {
		case p.variable && p.value == "@" && p.quoted:
			at++
		case p.quoted && !p.variable && p.value == "":
			opened++
		default:
			return false
		}
	}
	return at > 0 && opened == at
}

func assignment(w word) (string, word, bool) {
	if len(w) == 0 || w[0].quoted || w[0].variable {
		return "", nil, false
	}
	name, value, ok := strings.Cut(w[0].value, "=")
	if !ok || !validName(name) {
		return "", nil, false
	}
	result := append(word{{value: value}}, w[1:]...)
	return name, result, true
}

func (e *expansion) fields(w word, split bool) ([]field, error) {
	var fields []field
	var value, pattern strings.Builder
	ifs, assigned := e.fs.State.Env["IFS"]
	if !assigned {
		ifs = " \t\n"
	}
	present, glob := false, false
	pendingWhitespace := false
	flush := func(keepEmpty bool) {
		if value.Len() != 0 || keepEmpty {
			fields = append(fields, field{value.String(), pattern.String(), glob})
		}
		value.Reset()
		pattern.Reset()
		present, glob = false, false
		pendingWhitespace = false
	}
	if split && emptyQuotedAt(w) {
		return nil, nil
	}
	for _, p := range w {
		s := p.value
		if p.variable {
			var err error
			if s, err = e.parameter(p.value); err != nil {
				return nil, err
			}
		}
		if p.tilde {
			home, ok := e.fs.State.Env["HOME"]
			if value, assigned := e.assigned["HOME"]; assigned {
				home, ok = value, true
			}
			if !ok {
				return nil, fmt.Errorf("tilde expansion needs HOME, which is not set. Set HOME=/path first or use an explicit workspace path")
			}
			s = home
			p.quoted = true
		}
		e.bytes += len(s) + 1
		if e.bytes > maxExpansionBytes {
			return nil, fmt.Errorf("shell expansion exceeds %d bytes", maxExpansionBytes)
		}
		if p.quoted || !split || !p.variable {
			if pendingWhitespace {
				flush(false)
			}
			present = true
		}
		for i := 0; i < len(s); i++ {
			c := s[i]
			if split && p.variable && !p.quoted && strings.IndexByte(ifs, c) >= 0 {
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
			value.WriteByte(c)
			if c == '\\' || p.quoted && strings.ContainsRune("*?[]-^!", rune(c)) {
				pattern.WriteByte('\\')
			}
			if !p.quoted && strings.ContainsRune("*?[", rune(c)) {
				glob = true
			}
			pattern.WriteByte(c)
		}
	}
	flush(present && !pendingWhitespace)
	return fields, nil
}

func (e *expansion) words(ctx context.Context, w word) ([]string, error) {
	fields, err := e.fields(w, true)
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
		part = shellPattern(part)
		if _, err := path.Match(part, ""); err != nil {
			return nil, nil
		}
		literal, wildcard := literalPattern(part)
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
				if matched, _ := path.Match(part, entry.Name); matched {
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
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch {
		case c == '\\' && i+1 < len(pattern):
			result.WriteByte(c)
			i++
			result.WriteByte(pattern[i])
			first = false
		case c == '[' && !inClass:
			result.WriteByte(c)
			inClass, first = true, true
			if i+1 < len(pattern) && (pattern[i+1] == '!' || pattern[i+1] == '^') {
				i++
				result.WriteByte('^')
			}
		default:
			if inClass && c == '[' && strings.HasPrefix(pattern[i:], "[:") {
				if end := strings.Index(pattern[i+2:], ":]"); end >= 0 {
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
