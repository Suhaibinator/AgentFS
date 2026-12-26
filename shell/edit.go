package shell

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/Suhaibinator/AgentFS/scm"
)

func editCommands() map[string]Command {
	return map[string]Command{
		"mkdir":       mkdir,
		"touch":       touch,
		"tee":         teeCommand,
		"rm":          remove,
		"cp":          copyCommand,
		"mv":          moveCommand,
		"sed":         sed,
		"gofmt":       gofmtCommand,
		"apply_patch": applyPatch,
	}
}

// atomicEdit stages the entire command on a private copy of the overlay.
func atomicEdit(c *Call, edit func() error) error {
	original := c.FS
	staged := *original
	staged.State = original.State.Clone()
	c.FS = &staged
	defer func() { c.FS = original }()
	if c.shell != nil && len(c.shell.inputs) != 0 {
		c.inputTransfers = make(map[*fileInput]string)
		defer func() { c.inputTransfers = nil }()
	}
	if err := edit(); err != nil {
		return err
	}
	if c.inputTransfers != nil {
		c.commitInputTransfers(original.State, staged.State)
	}
	*original.State = *staged.State
	return nil
}

func editOptions(args []string, allowed string) (map[rune]bool, []string, error) {
	options := make(map[rune]bool)
	var operands []string
	parseOptions := true
	for _, arg := range args {
		if parseOptions && arg == "--" {
			parseOptions = false
		} else if parseOptions && strings.HasPrefix(arg, "--") {
			return nil, nil, usageErrorf("unsupported option %q", arg)
		} else if parseOptions && len(arg) > 1 && arg[0] == '-' {
			for _, option := range arg[1:] {
				if !strings.ContainsRune(allowed, option) {
					return nil, nil, usageErrorf("unsupported option -%c", option)
				}
				options[option] = true
			}
		} else {
			operands = append(operands, arg)
		}
	}
	return options, operands, nil
}

func mkdir(ctx context.Context, c *Call) error {
	options, paths, err := editOptions(c.Args, "p")
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		return usageErrorf("a directory path is required")
	}
	return atomicEdit(c, func() error {
		for _, name := range paths {
			if name == "" {
				return errors.New("cannot create directory '': No such file or directory")
			}
			if err := c.FS.Mkdir(ctx, name, options['p']); err != nil {
				return err
			}
		}
		return nil
	})
}

func remove(ctx context.Context, c *Call) error {
	options, paths, err := editOptions(c.Args, "frR")
	if err != nil {
		return err
	}
	if len(paths) == 0 && !options['f'] {
		return usageErrorf("a path is required")
	}
	recursive := options['r'] || options['R']
	// rm refuses a "." or ".." operand, as with "rm -rf .*", but still
	// removes the other operands and then exits with status 1.
	refused := false
	err = atomicEdit(c, func() error {
		for _, name := range paths {
			if name == "" {
				if options['f'] {
					continue
				}
				return errors.New("cannot remove '': No such file or directory")
			}
			leaf := path.Base(strings.TrimRight(name, "/"))
			if leaf == "." || leaf == ".." {
				refused = true
				if err := writeText(c.Stderr, fmt.Sprintf("rm: refusing to remove '.' or '..' directory: skipping %q\n", name)); err != nil {
					return err
				}
				continue
			}
			entry, err := c.FS.Stat(ctx, name)
			if options['f'] && errors.Is(err, fs.ErrNotExist) {
				absolute := c.FS.Abs(name)
				var pathError *fs.PathError
				if errors.As(err, &pathError) && pathError.Path != absolute {
					continue // A component removed by ".." was missing.
				}
				for dir := path.Dir(absolute); dir != "/"; dir = path.Dir(dir) {
					parent, err := c.FS.Stat(ctx, dir)
					if errors.Is(err, fs.ErrNotExist) {
						continue
					}
					if err != nil {
						return err
					}
					if !parent.Mode.IsDir() {
						return fmt.Errorf("cannot remove %q: %q is not a directory", name, dir)
					}
					break
				}
				continue
			}
			if err != nil {
				return err
			}
			if entry.Mode.IsDir() && !recursive {
				return fmt.Errorf("cannot remove %q without -r: is a directory", name)
			}
			if err := c.FS.Remove(ctx, name, recursive); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil && refused {
		return Exit(1)
	}
	return err
}

func copyCommand(ctx context.Context, c *Call) error {
	return transfer(ctx, c, false)
}

func moveCommand(ctx context.Context, c *Call) error {
	return transfer(ctx, c, true)
}

func transfer(ctx context.Context, c *Call, move bool) error {
	optionsAllowed := "frR"
	if move {
		optionsAllowed = "f"
	}
	options, paths, err := editOptions(c.Args, optionsAllowed)
	if err != nil {
		return err
	}
	if len(paths) < 2 {
		return usageErrorf("a source and destination are required")
	}
	for _, name := range paths {
		if name == "" {
			return usageErrorf("empty path")
		}
	}
	mode := copyOptions{recursive: move || options['r'] || options['R'], move: move, force: options['f']}
	destinationName := paths[len(paths)-1]
	destination := c.FS.Abs(destinationName)
	requireDirectory := strings.HasSuffix(destinationName, "/") || path.Base(destinationName) == "."
	sources := paths[:len(paths)-1]
	return atomicEdit(c, func() error {
		entry, err := c.FS.Stat(ctx, destinationName)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err != nil {
			if parent, _ := path.Split(strings.TrimRight(destinationName, "/")); parent != "" {
				if _, err := c.FS.Stat(ctx, parent); err != nil {
					return err
				}
			}
		}
		isDir := err == nil && entry.Mode.IsDir()
		if !isDir && len(sources) > 1 {
			return fmt.Errorf("destination %q must be a directory", destination)
		}
		for _, name := range sources {
			leaf := path.Base(name)
			if (leaf == ".." && (isDir || move)) || (leaf == "." && move) {
				return fmt.Errorf("cannot transfer %q", name)
			}
			entry, err := c.FS.Stat(ctx, name)
			if err != nil {
				return err
			}
			if !isDir && requireDirectory && !entry.Mode.IsDir() {
				return fmt.Errorf("destination %q must be a directory", destinationName)
			}
			source := c.FS.Abs(name)
			// Diagnostics use the caller's spelling, while all boundary
			// checks compare canonical paths in the virtual workspace.
			display := destinationName
			if isDir {
				display = strings.TrimSuffix(display, "/") + "/" + leaf
			}
			target := c.FS.Abs(display)
			if source == target {
				return fmt.Errorf("%q and %q are the same path", source, target)
			}
			if strings.HasPrefix(target+"/", strings.TrimSuffix(source, "/")+"/") {
				return fmt.Errorf("cannot copy %q into %q", source, target)
			}
			if err := mode.copyEntry(ctx, c, source, display, entry); err != nil {
				return err
			}
			if move {
				if err := c.FS.Remove(ctx, source, true); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

type copyOptions struct {
	recursive, move, force bool
}

func (o copyOptions) copyEntry(ctx context.Context, c *Call, source, display string, entry scm.Entry) (err error) {
	target := c.FS.Abs(display)
	if o.move {
		defer func() {
			if err == nil {
				c.FS.PreserveModTime(source, target)
				c.transferInputs(source, target)
			}
		}()
	}
	existing, err := c.FS.Stat(ctx, target)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	targetExists := err == nil
	// Without -R, cp reads a character device such as /dev/null as a file
	// and writes the data it reads, and it writes into an existing device
	// as it does into an existing file.
	contents := entry.Mode.IsRegular() || isCharDevice(entry.Mode) && !o.recursive
	if targetExists && existing.Mode.Type() != entry.Mode.Type() {
		switch {
		case contents && !o.move && (existing.Mode.IsRegular() || isCharDevice(existing.Mode)):
		case o.move && entry.Mode.IsRegular() && existing.Mode.Type() == fs.ModeSymlink:
			if err := c.FS.Remove(ctx, target, false); err != nil {
				return err
			}
		case o.recursive && entry.Mode.Type() == fs.ModeSymlink && existing.Mode.IsRegular():
			// WriteLink replaces the target directory entry.
		default:
			return fmt.Errorf("cannot replace %q with a different file type", target)
		}
	}
	switch {
	case contents:
		data, err := c.FS.ReadFile(ctx, source)
		if err != nil {
			return err
		}
		if targetExists && !o.move {
			// The session owns its files. An ordinary overwrite preserves
			// the destination's mode, even with -f. Only an unsuccessful
			// open causes -f to unlink and recreate the entry.
			if !existing.Mode.IsRegular() || existing.Mode.Perm()&0200 != 0 {
				c.transferInputs(target, target)
				return c.FS.WriteFile(ctx, target, data)
			}
			if !o.force {
				return fmt.Errorf("cannot create regular file '%s': Permission denied", display)
			}
			if err := c.FS.Remove(ctx, target, false); err != nil {
				return err
			}
		}
		mode := entry.Mode.Perm()
		if !o.move {
			mode &^= 0o022 // default shell umask for newly created files
		}
		return c.FS.WriteFileMode(ctx, target, data, mode)
	case entry.Mode.Type() == fs.ModeSymlink && o.recursive:
		data, err := c.FS.ReadBlob(ctx, source)
		if err != nil {
			return err
		}
		return c.FS.WriteLink(ctx, target, data, entry.Mode)
	case entry.Mode.IsDir() && o.recursive:
		if targetExists && o.move {
			children, err := c.FS.ReadDir(ctx, target)
			if err != nil {
				return err
			}
			if len(children) != 0 {
				return fmt.Errorf("cannot replace nonempty directory %q", target)
			}
		}
		if !targetExists {
			if err := c.FS.Mkdir(ctx, target, false); err != nil {
				return err
			}
		}
		children, err := c.FS.ReadDir(ctx, source)
		if err != nil {
			return err
		}
		for _, child := range children {
			childTarget := strings.TrimSuffix(display, "/") + "/" + child.Name
			if err := o.copyEntry(ctx, c, path.Join(source, child.Name), childTarget, child); err != nil {
				return err
			}
		}
		return nil
	case entry.Mode.IsDir():
		return fmt.Errorf("cannot copy %q without -r: is a directory", source)
	default:
		return fmt.Errorf("unsupported file type at %q", source)
	}
}

func isCharDevice(mode fs.FileMode) bool {
	return mode.Type() == fs.ModeDevice|fs.ModeCharDevice
}
