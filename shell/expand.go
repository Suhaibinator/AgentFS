package shell

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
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
	value    string
	pattern  string
	glob     bool
	implicit bool // trailing empty field available for an outer suffix
}

type expansion struct {
	fs                 *vfs.FS
	status             int
	nounset            bool
	localPWD           bool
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
	if !ok && name == "PWD" && !e.localPWD {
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

type fieldMode uint8

const (
	scalarField fieldMode = iota
	splitFields
	patternField
	declarationField
	operandFields
	quotedOperandFields
	quotedAtOperandFields
	unquotedAtOperandFields
	nestedAtOperandFields
	nestedQuotedOperandFields
)

func (e *expansion) fields(ctx context.Context, w word, split bool) ([]field, error) {
	if split {
		return e.expandFields(ctx, w, splitFields)
	}
	return e.expandFields(ctx, w, scalarField)
}

func (e *expansion) expandFields(ctx context.Context, w word, mode fieldMode) ([]field, error) {
	fields, _, err := e.expandWordFields(ctx, w, mode, nil)
	return fields, err
}

// Report positional parts emitted by the selected expansions, including
// those nested inside a default operand. Skipped operands do not count.
func (e *expansion) expandWordFields(ctx context.Context, w word, mode fieldMode, scalar func(expandedPart) error) ([]field, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	nestedAt := mode == nestedAtOperandFields
	switch mode {
	case nestedAtOperandFields:
		mode = quotedAtOperandFields
	case nestedQuotedOperandFields:
		mode = quotedOperandFields
	default:
		scalar = nil
	}
	quotedOperand := mode == quotedOperandFields
	unquotedAt := mode == unquotedAtOperandFields
	operand := mode == operandFields || quotedOperand || mode == quotedAtOperandFields || unquotedAt
	split := mode == splitFields || operand
	casePattern := mode == patternField
	var fields []field
	var value, pattern strings.Builder
	ifs := e.ifs()
	byteMode := split && !e.utf8Locale()
	// A standalone "$@" skips the second field split that Bash
	// performs on compound words containing positional expansions.
	standaloneAt := len(w) == 2 && opensQuotedAt(w, 0)
	quotedBytes := split && !byteMode && !standaloneAt && utf8.RuneCountInString(ifs) < len(ifs)
	mixed := quotedBytes && slices.ContainsFunc(w, func(p piece) bool {
		return p.isExpansion() && !p.quoted || p.variable && p.value == "@"
	})
	present, glob := false, false
	pendingWhitespace := false
	trailingQuotedSeparator := false
	// A selected $@ can trigger positional splitting even when
	// there are no arguments to emit.
	positional, leadingEmpty := mode == quotedAtOperandFields || unquotedAt, false
	implicit := false
	flush := func(keepEmpty bool) {
		// An explicit empty quote contributes a field even if the next
		// expansion starts or ends with IFS whitespace.
		if present || keepEmpty {
			if len(fields) == 0 && !present && pendingWhitespace {
				leadingEmpty = true
			}
			fields = append(fields, field{value.String(), pattern.String(), glob, implicit && value.Len() == 0})
		}
		value.Reset()
		pattern.Reset()
		present, glob, implicit = false, false, false
		pendingWhitespace = false
	}
	sawQuotedNull := false
	appendValue := func(part expandedPart) error {
		s, quoted, expanded := part.text, part.quoted, part.expanded
		// Empty scalars don't add a field after a delimiter. Bash also
		// remembers a quoted null from $*, an assignment or a nested
		// operand when a later $@ expands to one empty argument.
		if quotedOperand && s == "" {
			sawQuotedNull = sawQuotedNull || part.quotedNull
			if !part.positional || part.quotedNull || sawQuotedNull && len(e.positionals) == 1 {
				return nil
			}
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
			// Like read, Bash consumes one byte of a non-space IFS
			// separator adjacent to whitespace after a field. Remaining
			// continuation bytes are considered separately.
			if pendingWhitespace && (present || positional && len(fields) == 0) {
				if b := remaining[0]; b >= utf8.RuneSelf && strings.IndexByte(ifs, b) >= 0 {
					flush(false)
					remaining = remaining[1:]
					continue
				}
			}
			c, width := decodePOSIXRune(remaining, byteMode)
			segment := remaining[:width]
			remaining = remaining[width:]
			if quotedBytes && quoted && width > 1 && (mixed || positional) {
				// In a word that undergoes field splitting, Bash's quote
				// marker shields only the leading byte of a character.
				for j := range len(segment) {
					b := segment[j]
					last := j+1 == width && remaining == ""
					switch {
					case j == 0 || strings.IndexByte(ifs, b) < 0:
						present = true
						value.WriteByte(b)
						pattern.WriteByte(b)
					case part.positional && last && !unquotedAt:
						// A preceding continuation byte may already have
						// ended a field. Keep the final one for an outer suffix.
						if mode == quotedAtOperandFields {
							present = true
						}
						trailingQuotedSeparator = true
					default:
						flush(true)
					}
				}
				continue
			}
			splitLiteral := quotedOperand && !expanded && strings.ContainsRune(operandPunctuation, c)
			if split && (expanded && !quoted || splitLiteral) && strings.Contains(ifs, segment) {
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
	emptyQuote, trailingEmpty := false, false
	appendPart := func(part expandedPart) error {
		// In a nested unquoted operand, an empty quote or $@ can
		// coincide with the last empty field of a previous split.
		// Preserve its boundary for a suffix outside the braces.
		emptyScalar := part.quoted && !part.startsArgument && len(part.fields) == 0 && part.text == ""
		if unquotedAt && (part.quotedNull || len(part.fields) != 0) {
			// Multiple quoted nulls in the same field leave a boundary
			// for an outer suffix, but a single null survives the split.
			implicit = emptyQuote && emptyScalar && present && !pendingWhitespace
			emptyQuote = part.quotedNull
		}
		if nestedAt && trailingEmpty && emptyScalar && (part.quotedNull || part.positional && !sawQuotedNull) {
			implicit = true
			return nil
		}
		priorField := len(fields) != 0 && !leadingEmpty && !sawQuotedNull
		trailingEmpty = part.quotedNull && len(part.fields) != 0 && (len(part.fields) > 1 || priorField)
		// Wait for the entire quote to expand before classifying it
		// as empty. An empty final variable can follow nonempty text.
		if mode == splitFields || mode == quotedAtOperandFields {
			switch {
			case !part.quoted || len(part.fields) != 0:
				sawQuotedNull = sawQuotedNull || emptyQuote
				emptyQuote = false
			case part.text != "":
				emptyQuote = false
			case !part.expanded && part.quotedNull:
				sawQuotedNull = sawQuotedNull || emptyQuote
				emptyQuote = true
			}
		}
		// Text outside "$@" attaches to the final field after Bash
		// discards a trailing delimiter inside the quoted expansion.
		if trailingQuotedSeparator {
			if part.startsArgument || part.quoted && (part.text != "" || quotedOperand) {
				flush(true)
			}
			trailingQuotedSeparator = false
		}
		if len(part.fields) != 0 {
			// A nested empty scalar in a quoted operand, or a second
			// quoted null in the same word, adds no further field.
			if len(part.fields) == 1 && (quotedOperand && part.fields[0].value == "" || sawQuotedNull && part.quotedNull) {
				sawQuotedNull = true
				return nil
			}
			// The operand was already split and charged to the expansion
			// budget. Retain its quoting for the final pathname expansion.
			if pendingWhitespace {
				flush(false)
			}
			if part.quoted && len(part.fields) > 1 && len(fields) == 0 {
				// Each operand is emitted once. Reuse its storage, reading
				// each field before writing back to the same position.
				fields = part.fields[:0]
			}
			for i, f := range part.fields {
				if i%4096 == 0 {
					if err := ctx.Err(); err != nil {
						return err
					}
				}
				if i > 0 && part.quoted {
					// Only the first and last fields can join surrounding
					// text. Keep the completed fields between them intact.
					if i == 1 {
						flush(true)
					}
					if i+1 < len(part.fields) {
						f.implicit = mode == splitFields && f.implicit
						fields = append(fields, f)
						continue
					}
				} else if i > 0 {
					value.WriteByte(' ')
					pattern.WriteByte(' ')
				}
				present, glob = !f.implicit, glob || f.glob
				if mode == splitFields {
					// In the outer word a following positional boundary
					// consumes this empty field unless a quote preserves it.
					implicit = f.implicit
				}
				value.WriteString(f.value)
				pattern.WriteString(f.pattern)
			}
			return nil
		}
		if part.startsArgument {
			if implicit && value.Len() == 0 && (nestedAt || !present) {
				implicit, present = false, false
			} else if part.quoted || ifs == "" {
				flush(ifs != "" && !strings.ContainsRune(" \t\n", rune(ifs[0])))
			} else {
				// Feed the separator through the same IFS logic as a
				// delimiter appearing within an argument.
				_, width := decodePOSIXRune(ifs, byteMode)
				if err := appendValue(expandedPart{text: ifs[:width], expanded: true}); err != nil {
					return err
				}
			}
		}
		return appendValue(part)
	}
	// A later positional expansion changes how Bash consumes a multibyte
	// separator after leading IFS whitespace. Wait for the first such
	// expansion or the end of the word, so skipped operands don't count.
	waitForPositionals := mixed && strings.ContainsAny(ifs, " \t\n")
	var prefix []expandedPart
	flushPrefix := func(emit func(expandedPart) error) error {
		for _, part := range prefix {
			if err := emit(part); err != nil {
				return err
			}
		}
		prefix = nil
		return nil
	}
	emittedPositional := false
	if err := e.expandParts(ctx, w, split, quotedOperand, operand || mode == declarationField, func(part expandedPart) error {
		if len(part.fields) == 0 && !part.charged {
			e.bytes += len(part.text) + 1
			if e.bytes > maxExpansionBytes {
				return fmt.Errorf("shell expansion exceeds %d bytes", maxExpansionBytes)
			}
			part.charged = true
		}
		// Keep the prefix until a selected operand triggers splitting,
		// so assignments and substitutions run just once.
		hasPositionals := part.positional || quotedOperand && part.emptyQuotedAt
		if scalar != nil {
			// With a non-space first IFS character, a positional
			// split can leave just one field. Finish the enclosing
			// operand before attaching text outside its braces.
			splitAt := part.positional && len(ifs) != 0 && ifs[0] != ' '
			trigger := part.quoted && len(part.fields) != 0 && (len(part.fields) > 1 || part.quotedNull || splitAt)
			if quotedOperand {
				trigger = hasPositionals
			}
			if !trigger {
				prefix = append(prefix, part)
				return nil
			}
			scalar = nil
		}
		if hasPositionals {
			emittedPositional, positional = true, true
		}
		if waitForPositionals && !positional {
			prefix = append(prefix, part)
			return nil
		}
		if err := flushPrefix(appendPart); err != nil {
			return err
		}
		return appendPart(part)
	}); err != nil {
		return nil, false, err
	}
	if scalar != nil {
		return nil, false, flushPrefix(scalar)
	}
	if err := flushPrefix(appendPart); err != nil {
		return nil, false, err
	}
	// An unquoted $@ operand containing only delimiters contributes
	// one empty field. A completely empty operand contributes none.
	flush(!split || trailingQuotedSeparator || unquotedAt && pendingWhitespace && len(fields) == 0)
	// With positional expansion Bash consumes leading IFS whitespace
	// together with a following delimiter. Scalar variables retain the
	// empty field, and an explicit empty quote always survives.
	if positional && leadingEmpty && !(unquotedAt && len(fields) == 1) {
		fields = fields[1:]
	}
	if unquotedAt && len(fields) == 1 {
		// The last remaining field must carry the operand itself.
		fields[0].implicit = false
	}
	return fields, emittedPositional, nil
}

type expandedPart struct {
	text                             string
	quoted, expanded, startsArgument bool
	positional                       bool
	emptyQuotedAt                    bool // "$@" expanded to an empty scalar inside an assignment
	quotedNull                       bool // empty scalar retained during quoted operand expansion
	charged                          bool // forwarded by a nested operand without a split
	fields                           []field
}

func (p piece) isExpansion() bool {
	return p.variable || p.substitution != nil || p.parameter != nil || p.arithmetic != nil
}

// expandParts keeps quoting and positional argument boundaries until the
// containing word is split. A selected parameter operand contributes its parts
// directly so quotes inside ${NAME:-word} survive unquoted use of the expansion.
func (e *expansion) expandParts(ctx context.Context, w word, split, quoted, operand bool, emit func(expandedPart) error) error {
	// A quote spanning the whole default or alternate operand belongs
	// to that operand. An unquoted piece or a second opening quote
	// makes this a compound word, even if all its variables are empty.
	standaloneQuote := operand && len(w) != 0 && w[0].quoted && !slices.ContainsFunc(w[1:], func(p piece) bool {
		return !p.quoted || !p.isExpansion() && p.value == ""
	})
	for index, p := range w {
		partQuoted := quoted || p.quoted
		if split && p.variable && (p.value == "@" || p.value == "*" && !partQuoted) {
			if err := e.expandPositionals(p.value, partQuoted, operand, emit); err != nil {
				return err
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
		s, err := e.expandPiece(ctx, p, operand && !partQuoted)
		if err != nil {
			return err
		}
		quoteMarker := !standaloneQuote && !quoted && p.quoted && !p.isExpansion() && s == ""
		at := p.variable && p.value == "@"
		emptyQuotedAt := at && partQuoted && s == ""
		if err := emit(expandedPart{
			text: s, quoted: partQuoted || p.tilde, expanded: p.isExpansion() || operand && !partQuoted,
			positional: at && (!partQuoted || len(e.positionals) != 0), emptyQuotedAt: emptyQuotedAt,
			quotedNull: quoteMarker || quoted && p.variable && p.value == "*" && s == "",
		}); err != nil {
			return err
		}
	}
	return nil
}

func (e *expansion) expandPositionals(name string, quoted, operand bool, emit func(expandedPart) error) error {
	part := expandedPart{quoted: quoted, expanded: true, positional: name == "@" || !operand}
	if len(e.positionals) == 0 {
		if !part.positional || operand && quoted {
			return nil
		}
		// Preserve positional splitting for surrounding expansions
		// without contributing an empty field.
		part.quoted = false
		return emit(part)
	}
	// An unquoted $@ inside a default or alternate operand protects
	// each argument when IFS starts with a non-space.
	if operand && name == "@" && !quoted {
		if ifs := e.ifs(); ifs != "" && ifs[0] != ' ' {
			part.quoted = true
		}
	}
	for i, arg := range e.positionals {
		part.text, part.startsArgument = arg, i > 0
		if err := emit(part); err != nil {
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

func (e *expansion) expandPiece(ctx context.Context, p piece, unquotedOperand bool) (string, error) {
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
		// With empty IFS, a declaration or selected default word
		// turns unquoted $* into a space-separated list. Ordinary
		// assignments and quoted $* use the empty separator.
		if unquotedOperand && p.value == "*" && e.ifs() == "" {
			return strings.Join(e.positionals, " "), nil
		}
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
		var matcher *shellPattern
		if wildcard {
			if byteMode {
				part = patternBytes(part)
			}
			// Match whole characters, including when a * is followed by
			// another wildcard. Compile once for all directory entries.
			matcher = compileShellPattern(part, !byteMode)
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

// Git, ripgrep and C-locale shell globs operate on bytes. A private-use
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
