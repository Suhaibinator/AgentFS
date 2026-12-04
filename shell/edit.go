package shell

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"
)

func editCommands() map[string]Command {
	return map[string]Command{
		"mkdir":       mkdir,
		"rm":          remove,
		"cp":          copyCommand,
		"mv":          moveCommand,
		"sed":         sed,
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
	if err := edit(); err != nil {
		return err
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
		} else if parseOptions && len(arg) > 1 && arg[0] == '-' {
			for _, option := range arg[1:] {
				if !strings.ContainsRune(allowed, option) {
					return nil, nil, fmt.Errorf("unsupported option -%c", option)
				}
				options[option] = true
			}
		} else {
			if arg == "" {
				return nil, nil, errors.New("empty path")
			}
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
		return errors.New("mkdir requires a path")
	}
	return atomicEdit(c, func() error {
		for _, name := range paths {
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
		return errors.New("rm requires a path")
	}
	recursive := options['r'] || options['R']
	return atomicEdit(c, func() error {
		for _, name := range paths {
			leaf := path.Base(strings.TrimRight(name, "/"))
			if leaf == "." || leaf == ".." {
				return fmt.Errorf("cannot remove %q", name)
			}
			entry, err := c.FS.Stat(ctx, name)
			if options['f'] && errors.Is(err, fs.ErrNotExist) {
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
		return errors.New("a source and destination are required")
	}
	destination := c.FS.Abs(paths[len(paths)-1])
	sources := paths[:len(paths)-1]
	return atomicEdit(c, func() error {
		entry, err := c.FS.Stat(ctx, destination)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		isDir := err == nil && entry.Mode.IsDir()
		if !isDir && (len(sources) > 1 || strings.HasSuffix(paths[len(paths)-1], "/")) {
			return fmt.Errorf("destination %q must be a directory", destination)
		}
		for _, name := range sources {
			source := c.FS.Abs(name)
			target := destination
			if isDir {
				target = path.Join(destination, path.Base(source))
			}
			if source == target {
				return fmt.Errorf("%q and %q are the same path", source, target)
			}
			if strings.HasPrefix(target+"/", strings.TrimSuffix(source, "/")+"/") {
				return fmt.Errorf("cannot copy %q into %q", source, target)
			}
			if err := copyEntry(ctx, c, source, target, move || options['r'] || options['R'], move); err != nil {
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

func copyEntry(ctx context.Context, c *Call, source, target string, recursive, move bool) error {
	entry, err := c.FS.Stat(ctx, source)
	if err != nil {
		return err
	}
	existing, err := c.FS.Stat(ctx, target)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	targetExists := err == nil
	if targetExists && existing.Mode.Type() != entry.Mode.Type() {
		return fmt.Errorf("cannot replace %q with a different file type", target)
	}
	switch {
	case entry.Mode.IsRegular():
		data, err := c.FS.ReadFile(ctx, source)
		if err != nil {
			return err
		}
		return c.FS.WriteFileMode(ctx, target, data, entry.Mode)
	case entry.Mode.IsDir() && recursive:
		if targetExists && move {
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
			if err := copyEntry(ctx, c, path.Join(source, child.Name), path.Join(target, child.Name), true, move); err != nil {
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
