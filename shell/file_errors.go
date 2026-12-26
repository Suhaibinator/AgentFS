package shell

import (
	"errors"
	"fmt"
	"io/fs"
	"syscall"
)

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

func fileDiagnostic(command, name string, err error) error {
	reason, _ := linuxError(err)
	switch command {
	case "ls":
		return fmt.Errorf("cannot access '%s': %s", name, reason)
	case "head", "tail":
		return fmt.Errorf("cannot open '%s' for reading: %s", name, reason)
	case "cat", "cut", "nl":
		if name == "" {
			name = "''"
		}
	case "wc":
		if name == "" {
			return errors.New("invalid zero-length file name")
		}
	}
	return fmt.Errorf("%s: %s", name, reason)
}

func searchDiagnostic(ripgrep, single bool, name string, err error) error {
	if !ripgrep {
		return fileDiagnostic("grep", name, err)
	}
	reason, number := linuxError(err)
	if single {
		return fmt.Errorf("%s: IO error for operation on %s: %s (os error %d)", name, name, reason, number)
	}
	return fmt.Errorf("%s: %s (os error %d)", name, reason, number)
}
