package shell

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"go/scanner"
	"io"
	"io/fs"
	"path"
	"strings"
	"syscall"

	"github.com/Suhaibinator/AgentFS/scm"
)

type goFormatter struct {
	call              *Call
	list, write, diff bool
	status, limit     int
}

func gofmtCommand(ctx context.Context, c *Call) error {
	f := goFormatter{call: c, limit: defaultIntermediateBytes}
	if c.shell != nil {
		f.limit = min(f.limit, c.shell.limit)
	}
	// gofmt uses Go flags. In particular, a flag following a filename is
	// another operand and cannot unexpectedly enable in-place editing.
	flags := flag.NewFlagSet("gofmt", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.BoolVar(&f.list, "l", false, "list changed files")
	flags.BoolVar(&f.write, "w", false, "write formatted files")
	flags.BoolVar(&f.diff, "d", false, "show changes")
	if err := flags.Parse(c.Args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return writeText(c.Stdout, commandForms["gofmt"]+"\n")
		}
		if err := writeText(c.Stderr, fmt.Sprintf("gofmt: %v (supported form: %s)\n", err, commandForms["gofmt"])); err != nil {
			return err
		}
		return Exit(2)
	}
	if flags.NArg() == 0 {
		if f.write {
			if err := writeText(c.Stderr, "error: cannot use -w with standard input\n"); err != nil {
				return err
			}
			return Exit(2)
		}
		src, err := io.ReadAll(io.LimitReader(textContextReader{ctx, c.Stdin}, int64(f.limit)+1))
		if errors.Is(err, syscall.EISDIR) {
			if err := f.fileError("read", "/dev/stdin", err); err != nil {
				return err
			}
			return Exit(f.status)
		}
		if err != nil {
			return err
		}
		if err := f.process(ctx, "<standard input>", src, 0, true); err != nil {
			return err
		}
	}
	for _, root := range flags.Args() {
		var visitErr error
		err := walkPath(ctx, c.FS, root, func(name string, entry scm.Entry, depth int) error {
			if entry.Mode.IsDir() {
				return nil
			}
			if depth > 0 {
				if strings.HasPrefix(entry.Name, ".") || !strings.HasSuffix(entry.Name, ".go") {
					return nil
				}
				name = path.Clean(name)
			}
			visitErr = f.file(ctx, name, entry)
			return visitErr
		})
		if visitErr != nil {
			return visitErr
		}
		if err != nil {
			if root == "" {
				err = fs.ErrNotExist
			} else if !f.write && strings.Contains(root, "/") && errors.Is(err, fs.ErrNotExist) {
				// An explicit file may be reached through a linked parent.
				resolved, entry, readErr := resolveTextPath(ctx, c.FS, root)
				if readErr == nil && !entry.Mode.IsDir() {
					if err := f.read(ctx, root, resolved, entry.Mode); err != nil {
						return err
					}
					continue
				}
			}
			if err := f.fileError("lstat", root, err); err != nil {
				return err
			}
		}
	}
	return Exit(f.status)
}

func (f *goFormatter) fileError(op, name string, err error) error {
	if isLimitError(err) || isContextInterruption(err) || isBrokenPipe(err) {
		return err
	}
	reason, _ := linuxError(err)
	f.status = 2
	return writeText(f.call.Stderr, fmt.Sprintf("%s %s: %s\n", op, name, strings.ToLower(reason)))
}

func (f *goFormatter) file(ctx context.Context, name string, entry scm.Entry) error {
	target := name
	if entry.Mode.Type() == fs.ModeSymlink {
		// Writes through links are disabled throughout the workspace.
		if f.write {
			return f.fileError("open", name, fs.ErrPermission)
		}
		var err error
		target, entry, err = resolveTextPath(ctx, f.call.FS, name)
		if err != nil {
			return f.fileError("open", name, err)
		}
	}
	return f.read(ctx, name, target, entry.Mode)
}

func (f *goFormatter) read(ctx context.Context, name, target string, mode fs.FileMode) error {
	if mode.Perm()&0400 == 0 {
		return f.fileError("open", name, fs.ErrPermission)
	}
	src, err := f.call.FS.ReadFile(ctx, target)
	if err != nil {
		return f.fileError("read", name, err)
	}
	return f.process(ctx, name, src, mode, false)
}

func (f *goFormatter) process(ctx context.Context, name string, src []byte, mode fs.FileMode, stdin bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(src) > f.limit {
		return fmt.Errorf("%w: gofmt input %s exceeds %d bytes", ErrIntermediateLimit, name, f.limit)
	}
	formatted, err := formatGoSource(ctx, name, src, stdin, f.limit)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		if list, ok := errors.AsType[scanner.ErrorList](err); ok {
			f.status = 2
			for _, problem := range list {
				if problem.Pos.Filename == "" {
					problem.Pos.Filename = name
				}
				if err := writeText(f.call.Stderr, problem.Error()+"\n"); err != nil {
					return err
				}
			}
			return nil
		}
		return err
	}
	if len(formatted) > f.limit {
		return fmt.Errorf("%w: gofmt output exceeds %d bytes", ErrIntermediateLimit, f.limit)
	}
	if !f.list && !f.diff && !f.write {
		_, err := f.call.Stdout.Write(formatted)
		return err
	}
	if bytes.Equal(src, formatted) {
		return nil
	}
	if f.list {
		if err := writeText(f.call.Stdout, name+"\n"); err != nil {
			return err
		}
	}
	if f.write {
		if mode.Perm()&0200 == 0 {
			return f.fileError("open", name, fs.ErrPermission)
		}
		if err := f.call.FS.WriteFile(ctx, name, formatted); err != nil {
			return f.fileError("write", name, err)
		}
		if f.call.shell != nil {
			f.call.shell.files.replace(f.call.FS.Abs(name), formatted)
		}
	}
	if f.diff {
		f.status = max(f.status, 1)
		if err := writeText(f.call.Stdout, fmt.Sprintf("diff %s.orig %s\n--- %s.orig\n+++ %s\n", name, name, name, name)); err != nil {
			return err
		}
		return printUnifiedDiff(ctx, f.call.Stdout, src, formatted, 3, diffGo)
	}
	return nil
}
