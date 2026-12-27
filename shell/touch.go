package shell

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"syscall"
)

func touch(ctx context.Context, call *Call) error {
	noCreate, options := false, true
	var paths []string
	for _, arg := range call.Args {
		switch {
		case !options:
			paths = append(paths, arg)
		case arg == "--":
			options = false
		case arg == "--no-create":
			noCreate = true
		case strings.HasPrefix(arg, "--"):
			option, _, _ := strings.Cut(arg, "=")
			switch option {
			case "--date", "--reference", "--time":
				return usageErrorf("option %s is unsupported because touch uses the virtual modification clock", option)
			default:
				return usageErrorf("unsupported option %q", arg)
			}
		case strings.HasPrefix(arg, "-") && len(arg) > 1:
			for _, flag := range arg[1:] {
				switch flag {
				case 'c':
					noCreate = true
				case 'a', 'm', 'd', 't', 'r', 'A':
					return usageErrorf("option -%c is unsupported because touch uses the virtual modification clock", flag)
				default:
					return usageErrorf("unsupported option -%c", flag)
				}
			}
		default:
			paths = append(paths, arg)
		}
	}
	if len(paths) == 0 {
		return usageErrorf("missing file operand")
	}

	status := 0
	for _, name := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		// GNU touch treats "-" as the open standard output descriptor,
		// even after --. Only a named regular output has virtual metadata.
		if name == "-" {
			output := outputRedirect(call.Stdout)
			if output == nil || output.file.path == "" {
				continue
			}
			name = output.file.path
		}
		// The empty operand names a missing file for touch. It must never
		// be resolved to the current working directory.
		if noCreate && name == "" {
			continue
		}
		err := fs.ErrNotExist
		if name != "" {
			err = call.FS.Touch(ctx, name, !noCreate)
		}
		if err == nil {
			continue
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || isLimitError(err) {
			return err
		}
		// Strip only the outer VFS operation. Provider failures can wrap
		// private host paths and must retain their sanitized message.
		if pathError, ok := err.(*fs.PathError); ok {
			err = pathError.Err
		}
		reason := err.Error()
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, fs.ErrPermission) {
			reason, _ = linuxError(err)
		}
		action := "cannot touch"
		if noCreate || strings.HasSuffix(name, "/") {
			action = "setting times of"
		}
		if _, err := fmt.Fprintf(call.Stderr, "touch: %s %s: %s\n", action, call.quotePath(name), reason); err != nil {
			return err
		}
		status = 1
	}
	return Exit(status)
}
