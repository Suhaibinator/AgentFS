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
	bytes    int
	visits   int
	assigned map[string]string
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
	present, glob := false, false
	flush := func() {
		if present {
			fields = append(fields, field{value.String(), pattern.String(), glob})
		}
		value.Reset()
		pattern.Reset()
		present, glob = false, false
	}
	for _, p := range w {
		s := p.value
		if p.variable {
			s = e.fs.State.Env[p.value]
			if value, ok := e.assigned[p.value]; ok {
				s = value
			}
			switch p.value {
			case "?":
				s = strconv.Itoa(e.status)
			case "PWD":
				s = e.fs.State.Cwd
			}
		}
		e.bytes += len(s) + 1
		if e.bytes > maxExpansionBytes {
			return nil, fmt.Errorf("shell expansion exceeds %d bytes", maxExpansionBytes)
		}
		if p.quoted || !split || !p.variable {
			present = true
		}
		for i := 0; i < len(s); i++ {
			c := s[i]
			if split && p.variable && !p.quoted && strings.ContainsRune(" \t\n", rune(c)) {
				flush()
				continue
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
	flush()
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
	if strings.HasPrefix(pattern, "/") {
		prefixes[0] = "/"
	}
	components := strings.Split(strings.Trim(pattern, "/"), "/")
	for i, part := range components {
		if part == "" {
			continue
		}
		part = shellPattern(part)
		if _, err := path.Match(part, ""); err != nil {
			return nil, nil
		}
		literal, wildcard := literalPattern(part)
		directory := i < len(components)-1 || strings.HasSuffix(pattern, "/")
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
				if prefix == "" || prefix == "/" {
					return prefix + name
				}
				return prefix + "/" + name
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
				dir = "."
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
	if strings.HasSuffix(pattern, "/") {
		for i := range prefixes {
			prefixes[i] += "/"
		}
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
	inClass := false
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		result.WriteByte(c)
		switch {
		case c == '\\' && i+1 < len(pattern):
			i++
			result.WriteByte(pattern[i])
		case c == '[' && !inClass:
			inClass = true
			if i+1 < len(pattern) && pattern[i+1] == '!' {
				i++
				result.WriteByte('^')
			}
		case c == ']':
			inClass = false
		}
	}
	return result.String()
}

func (e *expansion) hereDocument(redirection redirect) (string, error) {
	for _, p := range redirection.target {
		if p.quoted {
			return redirection.body, nil
		}
	}
	body := redirection.body
	parts := word{{value: ""}}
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
				return "", err
			}
			if name != "" {
				parts = append(parts, piece{value: body[start:i]}, piece{value: name, variable: true})
				i, start = end, end
				continue
			}
		case '`':
			return "", fmt.Errorf("command substitution is unsupported in a here-document")
		}
		i++
	}
	parts = append(parts, piece{value: body[start:]})
	fields, err := e.fields(parts, false)
	if err != nil {
		return "", err
	}
	return fields[0].value, nil
}
