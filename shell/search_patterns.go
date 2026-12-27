package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp/syntax"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"
)

// Keep -e and -f in argument order. Ripgrep prefers the first alternative
// when several match at the same position.
type patternSource struct {
	value string
	file  bool
}

func (o *textSearch) loadPatterns(ctx context.Context, c *Call, rg bool) (patterns []string, usedStdin bool, err error) {
	budget := maxExpansionBytes
	for _, src := range o.sources {
		if !src.file {
			patterns = append(patterns, src.value)
			continue
		}
		name := src.value
		var data []byte
		if name == "-" {
			if usedStdin && rg {
				return nil, false, errors.New("error reading -f/--file from stdin: stdin has already been consumed")
			}
			usedStdin = true
			if rg {
				name = "<stdin>"
			}
			if c.Stdin != nil {
				data, err = io.ReadAll(io.LimitReader(textContextReader{ctx, c.Stdin}, int64(budget)+1))
			}
		} else {
			data, err = readTextFile(ctx, c.FS, name)
		}
		if err != nil {
			if rg && errors.Is(err, syscall.EISDIR) {
				return nil, false, fmt.Errorf("%s:Is a directory (os error 21)", name)
			}
			return nil, false, searchDiagnostic(rg, false, name, err)
		}
		for line := 1; len(data) != 0; line++ {
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
			raw, rest, terminated := bytes.Cut(data, []byte{'\n'})
			data = rest
			if rg && terminated {
				raw = bytes.TrimSuffix(raw, []byte{'\r'})
			}
			// Include per-pattern overhead so a file full of empty lines
			// cannot produce an unbounded slice of alternatives.
			budget -= len(raw) + len("(?:)|")
			if budget < 0 {
				return nil, false, errors.New("pattern file too large")
			}
			if rg && !utf8.Valid(raw) {
				return nil, false, invalidPatternBytes(name, line, raw)
			}
			patterns = append(patterns, string(raw))
		}
	}
	if rg && usedStdin && slices.Contains(o.paths, "-") {
		return nil, false, errors.New("error: attempted to read patterns from stdin while also searching stdin")
	}
	if o.flags['S'] {
		o.flags['i'] = smartIgnoreCase(patterns, o.flags['F'])
	}
	return patterns, usedStdin, nil
}

func invalidPatternBytes(name string, line int, raw []byte) error {
	var escaped strings.Builder
	offset := -1
	for pos := 0; pos < len(raw); {
		r, width := utf8.DecodeRune(raw[pos:])
		if r == utf8.RuneError && width == 1 {
			if offset < 0 {
				offset = pos
			}
			fmt.Fprintf(&escaped, "\\x%02X", raw[pos])
		} else if r < 32 || r == 127 {
			fmt.Fprintf(&escaped, "\\x%02X", r)
		} else {
			escaped.WriteRune(r)
		}
		pos += width
	}
	return fmt.Errorf(`%s:%d: found invalid UTF-8 in pattern at byte offset %d: %s (disable Unicode mode and use hex escape sequences to match arbitrary bytes in a pattern, e.g., '(?-u)\xFF')`, name, line, offset, &escaped)
}

// compilePatterns translates the command's pattern dialect once, before
// walking any inputs. Only build the position-tracking VM when required.
func (options *textSearch) compilePatterns(c *Call, rawPatterns []string, ripgrep, needPositions bool) ([]*lineRegexp, error) {
	flags := options.flags
	var expressions []string
	utf8Locale := true
	if options.files {
		return nil, nil // listing paths needs no matcher
	}
	if ripgrep {
		pattern, err := options.ripgrepPattern(rawPatterns)
		if err != nil {
			return nil, err
		}
		expressions = append(expressions, pattern)
	} else {
		if c.FS != nil && c.FS.State != nil {
			utf8Locale = usesUTF8Locale(c.FS.State.Env)
		}
		var warnings []string
		dialect := posixDialect{
			extended: flags['E'], gnuGrep: true,
			byteMode: !utf8Locale, unicodeClasses: utf8Locale, ignoreCase: flags['i'],
			backreferenceHint: "Use grep -F for literal text",
			warning:           func(message string) { warnings = append(warnings, message) },
		}
		for _, argument := range rawPatterns {
			for pattern := range strings.SplitSeq(argument, "\n") {
				if flags['F'] {
					pattern = posixFixedPattern(pattern, utf8Locale, flags['i'])
				} else {
					var err error
					raw := pattern
					if pattern, err = translatePOSIX(pattern, dialect); err != nil {
						return nil, grepSyntaxError(raw, err)
					}
				}
				expressions = append(expressions, pattern)
			}
		}
		for _, warning := range warnings {
			if err := writeText(c.Stderr, "grep: warning: "+warning+"\n"); err != nil {
				return nil, err
			}
		}
	}
	// A single alternation chooses the earliest, longest POSIX match
	// across all -e patterns before advancing, including overlapping ones.
	if needPositions && len(expressions) > 1 {
		expressions = []string{strings.Join(expressions, "|")}
	}
	var patterns []*lineRegexp
	for _, pattern := range expressions {
		if flags['x'] {
			pattern = "^(?:" + pattern + ")$"
		} else if flags['w'] && (needPositions || flags['U']) {
			pattern = wordMarker(previousNonWordAssertion, 0) + "(?:" + pattern + ")" + wordMarker(nextNonWordAssertion, 0)
		} else if flags['w'] {
			word := "[:alnum:]_"
			if ripgrep && !options.byteMode {
				word = ripgrepWordClass
			} else if !ripgrep && utf8Locale {
				word = shellGlobClass("word", true)
			}
			delimiter := "[^" + word + "]"
			pattern = "(?:^|" + delimiter + ")(?:" + pattern + ")(?:$|" + delimiter + ")"
		}
		if !ripgrep && options.recordEnd == "\x00" {
			pattern = "(?s)" + pattern
		}
		var compiled *lineRegexp
		var err error
		if ripgrep {
			if flags['i'] {
				pattern = "(?i)" + pattern
			}
			if flags['U'] || options.crlf || options.recordEnd == "\x00" {
				pattern = "(?m)" + pattern
				if flags['U'] && options.dotall {
					pattern = "(?s)" + pattern
				}
			}
			// Go decodes an invalid byte as U+FFFD. Rust's Unicode matcher
			// skips those bytes, but can still select the rest of the line.
			// A plain fixed string without U+FFFD cannot consume a bad byte.
			word := unicodeWordRune
			if options.byteMode {
				word = asciiWordRune
			}
			rejectInvalid := !options.byteMode && (!flags['F'] || flags['w'] || strings.ContainsRune(pattern, utf8.RuneError))
			compiled, err = compileLineRegexpMode(pattern, word, options.byteMode, rejectInvalid, needPositions || flags['U'] || options.crlf)
			if err == nil {
				compiled.strictNonWord = !options.byteMode
				if options.byteMode {
					compiled.byteBias = rawByteBias
				}
			}
			if err == nil && options.crlf {
				compiled.crlf = true
				compiled.allowCR = flags['U']
				options.crlfTextEnd = slices.ContainsFunc(compiled.prog.Inst, func(inst syntax.Inst) bool {
					return inst.Op == syntax.InstEmptyWidth && syntax.EmptyOp(inst.Arg)&syntax.EmptyEndText != 0
				})
			}
		} else if utf8Locale {
			compiled, err = compileLineRegexpMode(pattern, posixUnicodeWordRune, false, true, needPositions)
		} else {
			compiled, err = compileLineRegexpMode(pattern, asciiWordRune, true, false, needPositions)
		}
		if err != nil {
			if ripgrep {
				return nil, ripgrepSyntaxError(rawPatterns, err)
			}
			return nil, errors.New("Invalid regular expression")
		}
		if needPositions && !ripgrep {
			compiled.Longest()
		}
		patterns = append(patterns, compiled)
	}
	return patterns, nil
}
