package shell

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"github.com/Suhaibinator/AgentFS/scm"
)

// A missing VFS entry may be below a regular file. For an edit operand,
// distinguish that case from a missing parent without letting a later
// ".." hide the component where lookup actually failed.
func (c *Call) statEditPath(ctx context.Context, name string) (scm.Entry, error) {
	if name == "" {
		return scm.Entry{}, fs.ErrNotExist
	}
	entry, err := c.FS.Stat(ctx, name)
	if !errors.Is(err, fs.ErrNotExist) {
		return entry, err
	}
	if failed, ok := err.(*fs.PathError); ok {
		name = failed.Path
	}
	for parent := path.Dir(c.FS.Abs(name)); parent != "/"; parent = path.Dir(parent) {
		dir, lookup := c.FS.Stat(ctx, parent)
		if errors.Is(lookup, fs.ErrNotExist) {
			continue
		}
		if lookup != nil {
			return scm.Entry{}, lookup
		}
		if !dir.Mode.IsDir() {
			return scm.Entry{}, syscall.ENOTDIR
		}
		break
	}
	return entry, err
}

func (c *Call) editPathError(action, name string, err error) error {
	if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) && !errors.Is(err, fs.ErrPermission) {
		return err
	}
	reason, _ := linuxError(err)
	return fmt.Errorf("%s %s: %s", action, c.quotePath(name), reason)
}

// C.UTF-8 includes space separators, format characters and private-use
// characters in [:print:]. An invalid byte decodes as a one-byte RuneError.
func printablePathRune(r rune, size int, wide bool) bool {
	if r < utf8.RuneSelf {
		return r >= ' ' && r <= '~'
	}
	return wide && size > 1 && unicode.Is(posixAssigned, r) &&
		(unicode.IsGraphic(r) || unicode.In(r, unicode.Cf, unicode.Co))
}

func printablePath(name string, wide bool) bool {
	for len(name) > 0 {
		r, n := utf8.DecodeRuneInString(name)
		if !printablePathRune(r, n, wide) {
			return false
		}
		name = name[n:]
	}
	return true
}

// Some coreutils diagnostics omit quotes for a simple shell word.
func (c *Call) quoteOperand(name string) string {
	wide := c.FS != nil && usesUTF8Locale(c.FS.State.Env)
	if name == "" || name == "{" || name == "}" || name[0] == '#' || name[0] == '~' ||
		strings.ContainsAny(name, " !:^=|&;()<>*?['$`\"\\") || !printablePath(name, wide) {
		return c.quotePath(name)
	}
	return name
}

// Coreutils quotes operands as shell words. Control bytes and bytes
// outside the current character set use shell escapes in diagnostics.
func (c *Call) quotePath(name string) string {
	wide := c.FS != nil && usesUTF8Locale(c.FS.State.Env)
	if strings.Contains(name, "'") && !strings.ContainsAny(name, "!\"$`\\") && printablePath(name, wide) {
		return "\"" + name + "\""
	}
	var text strings.Builder
	text.WriteByte('\'')
	escaped := false
	for len(name) != 0 {
		r, n := utf8.DecodeRuneInString(name)
		if r == '\'' {
			text.WriteString("'\\''")
			escaped = false
		} else if printablePathRune(r, n, wide) {
			if escaped {
				text.WriteString("''")
			}
			text.WriteString(name[:n])
			escaped = false
		} else {
			if !escaped {
				text.WriteString("'$'")
			}
			escaped = true
			writePathEscapes(&text, name[:n])
		}
		name = name[n:]
	}
	text.WriteByte('\'')
	return text.String()
}

func writePathEscapes(text *strings.Builder, raw string) {
	for _, b := range []byte(raw) {
		if i := strings.IndexByte("\a\b\f\n\r\t\v", b); i >= 0 {
			text.WriteByte('\\')
			text.WriteByte("abfnrtv"[i])
		} else {
			fmt.Fprintf(text, "\\%03o", b)
		}
	}
}

// GNU find uses locale quotation marks and backslash escapes in diagnostic
// paths. Only the closing quotation mark needs to be escaped.
func (c *Call) quoteFindPath(name string) string {
	wide := usesUTF8Locale(c.FS.State.Env)
	left, right := '\'', '\''
	if wide {
		left, right = '‘', '’'
	}
	var text strings.Builder
	text.WriteRune(left)
	for len(name) > 0 {
		r, n := utf8.DecodeRuneInString(name)
		if printablePathRune(r, n, wide) {
			if r == '\\' || r == right {
				text.WriteByte('\\')
			}
			text.WriteString(name[:n])
		} else {
			writePathEscapes(&text, name[:n])
		}
		name = name[n:]
	}
	text.WriteRune(right)
	return text.String()
}

// linuxError describes the error at the virtual operand. Never interpolate
// a provider's message or a path from the host.
func linuxError(err error) (string, int) {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "No such file or directory", 2
	case errors.Is(err, fs.ErrPermission):
		return "Permission denied", 13
	case errors.Is(err, syscall.ENOTDIR):
		return "Not a directory", 20
	case errors.Is(err, syscall.EISDIR):
		return "Is a directory", 21
	case errors.Is(err, syscall.ENAMETOOLONG):
		return "File name too long", 36
	case errors.Is(err, syscall.ELOOP):
		return "Too many levels of symbolic links", 40
	case errors.Is(err, fs.ErrInvalid):
		return "Invalid argument", 22
	}
	return "Input/output error", 5
}

func (c *Call) fileDiagnostic(command, name string, err error) error {
	reason, _ := linuxError(err)
	switch command {
	case "ls":
		return fmt.Errorf("cannot access %s: %s", c.quotePath(name), reason)
	case "head", "tail":
		return fmt.Errorf("cannot open %s for reading: %s", c.quotePath(name), reason)
	case "sort":
		action := "cannot read"
		if errors.Is(err, syscall.EISDIR) {
			action = "read failed"
		}
		return fmt.Errorf("%s: %s: %s", action, c.quoteOperand(name), reason)
	case "cat", "cut", "nl", "tee", "wc", "uniq":
		if command == "wc" && name == "" {
			return errors.New("invalid zero-length file name")
		}
		if command == "uniq" && errors.Is(err, syscall.EISDIR) {
			return fmt.Errorf("error reading %s: %s", c.quotePath(name), reason)
		}
		name = c.quoteOperand(name)
	}
	return fmt.Errorf("%s: %s", name, reason)
}

func searchDiagnostic(ripgrep, single bool, name string, err error) error {
	reason, number := linuxError(err)
	if !ripgrep {
		return fmt.Errorf("%s: %s", name, reason)
	}
	if single {
		return fmt.Errorf("%s: IO error for operation on %s: %s (os error %d)", name, name, reason, number)
	}
	return fmt.Errorf("%s: %s (os error %d)", name, reason, number)
}
