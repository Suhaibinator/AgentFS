package shell

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"
	"syscall"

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
	if c.shell != nil && len(c.shell.files) != 0 {
		c.fileTransfers = make(map[*redirectFile]string)
		defer func() { c.fileTransfers = nil }()
		// Once an operand has replaced a path, subsequent operands
		// must read the staged contents, even if an old writer is open.
		c.FS = staged.WithBufferedWrites(func(path string) ([]byte, bool) {
			if original.State.Modified[path] != staged.State.Modified[path] || original.State.Overlay[path] != staged.State.Overlay[path] {
				return nil, false
			}
			return c.shell.files.read(path)
		})
	}
	if err := edit(); err != nil {
		return err
	}
	if c.fileTransfers != nil {
		c.commitFileTransfers(original.State, staged.State)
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
	var refused []string
	err = atomicEdit(c, func() error {
		for _, name := range paths {
			entry, err := c.statEditPath(ctx, name)
			// GNU rm -f treats both a missing path and one blocked by a
			// non-directory as absent. Never retry the cleaned path: a
			// failed lookup before ".." can hide a real file after it.
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
				if options['f'] {
					continue
				}
				return c.editPathError("cannot remove", name, err)
			}
			if err != nil {
				return err
			}
			if entry.Mode.IsDir() && !recursive {
				return fmt.Errorf("cannot remove %s: Is a directory", c.quotePath(name))
			}
			if leaf := path.Base(name); leaf == "." || leaf == ".." {
				refused = append(refused, name)
				continue
			}
			if err := c.removePath(ctx, name, recursive); err != nil {
				return err
			}
		}
		return nil
	})
	// Redirected diagnostics are writes to the live workspace. Send them
	// after the staged edit so its commit cannot undo their timestamps.
	for _, name := range refused {
		if writeErr := writeText(c.Stderr, fmt.Sprintf("rm: refusing to remove '.' or '..' directory: skipping %s\n", c.quotePath(name))); writeErr != nil {
			return writeErr
		}
	}
	if err == nil && len(refused) != 0 {
		return Exit(1)
	}
	return err
}

// FS.Remove protects the active working directory. A pipeline stage or
// substitution must also leave the directories it will restore intact.
func (c *Call) removePath(ctx context.Context, name string, recursive bool) error {
	if recursive && c.shell != nil {
		target := c.FS.Abs(name)
		for cwd := range c.shell.savedCwds {
			if pathInDirectory(*cwd, target) {
				return fmt.Errorf("cannot remove %q: directory contains the working directory", name)
			}
		}
	}
	return c.FS.Remove(ctx, name, recursive)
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
	mode := copyOptions{recursive: move || options['r'] || options['R'], move: move, force: options['f']}
	destinationName := paths[len(paths)-1]
	destination := c.FS.Abs(destinationName)
	sources := paths[:len(paths)-1]
	oldCwd := c.FS.State.Cwd
	moved := make(directoryMoves)
	err = atomicEdit(c, func() error {
		dest, destErr := c.statEditPath(ctx, destinationName)
		isDir := destErr == nil && dest.Mode.IsDir()
		if !isDir && len(sources) > 1 {
			if destErr == nil {
				destErr = syscall.ENOTDIR
			}
			return c.editPathError("target", destinationName, destErr)
		}
		for _, name := range sources {
			entry, err := c.statEditPath(ctx, name)
			if err != nil {
				return c.editPathError("cannot stat", name, err)
			}
			if destErr != nil && !errors.Is(destErr, fs.ErrNotExist) {
				return c.editPathError("cannot stat", destinationName, destErr)
			}
			if !mode.recursive && entry.Mode.IsDir() {
				return fmt.Errorf("-r not specified; omitting directory %s", c.quotePath(name))
			}
			if destErr != nil {
				if err := mode.checkNewDestination(ctx, c, name, destinationName, entry); err != nil {
					return err
				}
			}
			leaf := path.Base(name)
			source := c.FS.Abs(name)
			// Keep the destination fixed even if a preceding source moved
			// our working directory. Diagnostics use the original spelling.
			display, target := destinationName, destination
			if isDir {
				display = strings.TrimSuffix(display, "/") + "/" + leaf
				target = path.Join(destination, leaf)
			}
			if move && (leaf == "." || leaf == "..") {
				if destErr == nil && !isDir {
					return fmt.Errorf("cannot overwrite non-directory %s with directory %s", c.quotePath(display), c.quotePath(name))
				}
				return fmt.Errorf("cannot move %s to %s: Device or resource busy", c.quotePath(name), c.quotePath(display))
			}
			if leaf == ".." && isDir {
				return fmt.Errorf("cannot transfer %q", name)
			}
			if source == target {
				return fmt.Errorf("%s and %s are the same file", c.quotePath(name), c.quotePath(display))
			}
			if strings.HasPrefix(target+"/", strings.TrimSuffix(source, "/")+"/") {
				if move {
					return fmt.Errorf("cannot move %s to a subdirectory of itself, %s", c.quotePath(name), c.quotePath(display))
				}
				return fmt.Errorf("cannot copy a directory, %s, into itself, %s", c.quotePath(name), c.quotePath(display))
			}
			if err := mode.copyEntry(ctx, c, name, display, target, entry); err != nil {
				return err
			}
			if move {
				if entry.Mode.IsDir() {
					if err := moved.rename(c, source, target); err != nil {
						return err
					}
				}
				if err := c.FS.Remove(ctx, source, true); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil || c.shell == nil {
		return err
	}
	if oldCwd != c.FS.State.Cwd {
		c.shell.rememberMovedCwd(c.FS.State.Env, oldCwd)
	}
	for cwd, target := range moved {
		saved := c.shell.savedCwds[cwd]
		saved.shell.rememberMovedCwd(saved.env, *cwd)
		*cwd = target
	}
	return nil
}

func pathInDirectory(name, dir string) bool {
	return name == dir || dir == "/" || strings.HasPrefix(name, dir+"/")
}

// The active directory lives in the staged overlay. Suspended shells
// keep theirs on the stack, so delay updating them until the edit commits.
type directoryMoves map[*string]string

func (moves directoryMoves) rename(c *Call, source, target string) error {
	relocate := func(cwd string) (string, error) {
		if pathInDirectory(cwd, target) {
			return "", fmt.Errorf("cannot replace %q: directory contains the working directory", target)
		}
		if !pathInDirectory(cwd, source) {
			return cwd, nil
		}
		if !c.sameMount(source, target) {
			return "", fmt.Errorf("cannot move working directory %q across mounts", cwd)
		}
		return target + strings.TrimPrefix(cwd, source), nil
	}
	if c.shell != nil {
		for cwd := range c.shell.savedCwds {
			name, ok := moves[cwd]
			if !ok {
				name = *cwd
			}
			next, err := relocate(name)
			if err != nil {
				return err
			}
			if next != name {
				moves[cwd] = next
			}
		}
	}
	next, err := relocate(c.FS.State.Cwd)
	if err == nil {
		c.FS.State.Cwd = next
	}
	return err
}

type copyOptions struct {
	recursive, move, force bool
}

// Check the caller's spelling before cleaning the path. Never treat an
// empty destination as the current working directory.
func (o copyOptions) checkNewDestination(ctx context.Context, c *Call, name, display string, entry scm.Entry) error {
	if display == "" {
		switch {
		case o.move && entry.Mode.IsDir():
			return fmt.Errorf("cannot move %s to '': Device or resource busy", c.quotePath(name))
		case o.move:
			return fmt.Errorf("cannot overwrite directory '' with non-directory %s", c.quotePath(name))
		case entry.Mode.IsDir():
			return usageErrorf("empty path")
		default:
			return c.editPathError("cannot create regular file", display, fs.ErrNotExist)
		}
	}
	var err error
	if parent, _ := path.Split(strings.TrimRight(display, "/")); parent != "" {
		_, err = c.statEditPath(ctx, parent)
	}
	if err == nil && !entry.Mode.IsDir() && (strings.HasSuffix(display, "/") || path.Base(display) == ".") {
		err = syscall.ENOTDIR
	}
	if err == nil {
		return nil
	}
	action := "cannot create regular file"
	if o.move {
		action = "cannot move " + c.quotePath(name) + " to"
	} else if entry.Mode.IsDir() {
		action = "cannot create directory"
	}
	return c.editPathError(action, display, err)
}

func (c *Call) sameMount(source, target string) bool {
	from, _, _ := c.FS.MountFor(source)
	to, _, _ := c.FS.MountFor(target)
	return from == to
}

func (o copyOptions) copyEntry(ctx context.Context, c *Call, name, display, target string, entry scm.Entry) (err error) {
	source := c.FS.Abs(name)
	if o.move {
		defer func() {
			if err == nil {
				c.FS.PreserveModTime(source, target)
				c.transferFiles(source, target)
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
		case entry.Mode.IsDir():
			return fmt.Errorf("cannot overwrite non-directory %s with directory %s", c.quotePath(display), c.quotePath(name))
		case existing.Mode.IsDir():
			return fmt.Errorf("cannot overwrite directory %s with non-directory %s", c.quotePath(display), c.quotePath(name))
		default:
			return fmt.Errorf("cannot replace %q with a different file type", target)
		}
	}
	switch {
	case contents:
		// Open the source before overwriting or unlinking even with -f.
		// Only a same-filesystem rename needs no read permission.
		var data []byte
		if entry.Mode.IsRegular() && entry.Mode.Perm()&0400 == 0 && !(o.move && c.sameMount(source, target)) {
			err = fs.ErrPermission
		} else {
			data, err = c.FS.ReadFile(ctx, source)
		}
		if errors.Is(err, fs.ErrPermission) {
			return fmt.Errorf("cannot open %s for reading: Permission denied", c.quotePath(name))
		}
		if err != nil {
			return err
		}
		if targetExists && !o.move {
			// The session owns its files. An ordinary overwrite preserves
			// the destination's mode, even with -f. Only an unsuccessful
			// open causes -f to unlink and recreate the entry.
			if !existing.Mode.IsRegular() || existing.Mode.Perm()&0200 != 0 {
				c.transferFiles(target, target)
				return c.FS.WriteFile(ctx, target, data)
			}
			if !o.force {
				return c.editPathError("cannot create regular file", display, fs.ErrPermission)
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
				return fmt.Errorf("cannot overwrite %s: Directory not empty", c.quotePath(display))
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
			childName := strings.TrimSuffix(name, "/") + "/" + child.Name
			childTarget := strings.TrimSuffix(display, "/") + "/" + child.Name
			if err := o.copyEntry(ctx, c, childName, childTarget, path.Join(target, child.Name), child); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("unsupported file type at %q", source)
	}
}

func isCharDevice(mode fs.FileMode) bool {
	return mode.Type() == fs.ModeDevice|fs.ModeCharDevice
}
