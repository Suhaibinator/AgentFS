package gh

// Owner: G4 (runs + api). sanitizeText and sanitizeJSON port go-gh's
// asciisanitizer (MIT License, Copyright (c) 2021 GitHub Inc.,
// github.com/cli/go-gh v2.17.1 pkg/asciisanitizer), which gh applies to API
// responses and to run logs: C0 and C1 control characters other than tab,
// newline, vertical tab and carriage return become caret notation, so
// output cannot drive a terminal. Unlike go-gh, invalid UTF-8 is passed
// through instead of failing.

import (
	"bytes"
	"strings"
	"unicode/utf8"
)

// caret maps a control code point to its caret notation.
func caret(r rune) (string, bool) {
	switch {
	case r == '\t' || r == '\n' || r == '\v' || r == '\r':
		return "", false
	case r >= 0 && r < 0x20:
		return controlCaret(r), true
	case r >= 0x80 && r < 0xa0:
		return controlCaret(r - 0x80), true
	}
	return "", false
}

func controlCaret(r rune) string {
	if r == 0x1c {
		return `^\\`
	}
	return "^" + string(rune('@'+r))
}

// sanitizeText replaces control characters in plain text.
func sanitizeText(s string) string {
	if !needsSanitizing(s) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r != utf8.RuneError || size > 1 {
			if repl, ok := caret(r); ok {
				b.WriteString(repl)
				i += size
				continue
			}
		}
		b.WriteString(s[i : i+size])
		i += size
	}
	return b.String()
}

func needsSanitizing(s string) bool {
	for _, r := range s {
		if _, ok := caret(r); ok {
			return true
		}
	}
	return false
}

// sanitizeJSON replaces control characters and the JSON escapes \u0000 to
// \u001f and \u0080 to \u009f (except tab, newline, vertical tab and
// carriage return) in a JSON document.
func sanitizeJSON(data []byte) []byte {
	if !bytes.Contains(data, []byte(`\u00`)) && !needsSanitizing(string(data)) {
		return data
	}
	var out bytes.Buffer
	out.Grow(len(data))
	addEscape := false
	for i := 0; i < len(data); {
		r, size := utf8.DecodeRune(data[i:])
		if r != utf8.RuneError || size > 1 {
			if repl, ok := caret(r); ok {
				out.WriteString(repl)
				i += size
				continue
			}
		}
		if i+6 <= len(data) {
			if repl, ok := jsonEscapeCaret(data[i : i+6]); ok {
				if addEscape {
					out.WriteByte('\\')
					addEscape = false
				}
				out.WriteString(repl)
				i += 6
				continue
			}
		}
		out.Write(data[i : i+size])
		if r == '\\' {
			addEscape = !addEscape
		} else {
			addEscape = false
		}
		i += size
	}
	return out.Bytes()
}

func jsonEscapeCaret(b []byte) (string, bool) {
	if b[0] != '\\' || b[1] != 'u' || b[2] != '0' || b[3] != '0' {
		return "", false
	}
	hi, lo := unhex(b[4]), unhex(b[5])
	if hi < 0 || lo < 0 {
		return "", false
	}
	r := rune(hi<<4 | lo)
	if r == '\t' || r == '\n' || r == '\v' || r == '\r' {
		return "", false
	}
	if r < 0x20 {
		return controlCaret(r), true
	}
	if r >= 0x80 && r < 0xa0 {
		return controlCaret(r - 0x80), true
	}
	return "", false
}

func unhex(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}
