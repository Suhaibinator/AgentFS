package shell

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

func navigationCommands() map[string]Command {
	return map[string]Command{
		"pwd":  pwd,
		"cd":   cd,
		"ls":   ls,
		"tree": tree,
		"find": find,
	}
}

func pwd(_ context.Context, call *Call) error {
	_, args, err := editOptions(call.Args, "LP")
	if err != nil {
		return err
	}
	if len(args) > 0 {
		return usageErrorf("unexpected argument %q", args[0])
	}
	_, err = fmt.Fprintln(call.Stdout, call.FS.State.Cwd)
	return err
}

func cd(ctx context.Context, call *Call) error {
	args := call.Args
	for len(args) > 0 && len(args[0]) > 1 && args[0][0] == '-' && args[0] != "--" {
		if strings.Trim(args[0][1:], "LP") != "" {
			return usageErrorf("unsupported option %q", args[0])
		}
		args = args[1:]
	}
	previous := false
	if len(args) != 0 && args[0] == "--" {
		args = args[1:]
	} else if len(args) > 0 && args[0] == "-" {
		previous = true
	}
	if len(args) > 1 {
		return usageErrorf("expected at most one path")
	}
	env := call.FS.State.Env
	var target string
	switch {
	case previous:
		oldpwd, ok := env["OLDPWD"]
		if !ok {
			return fmt.Errorf("OLDPWD not set")
		}
		target = oldpwd
	case len(args) == 1:
		target = args[0]
	default:
		home, ok := env["HOME"]
		if !ok {
			return fmt.Errorf("HOME not set")
		}
		target = home
	}
	if target == "" {
		return nil
	}
	from := call.FS.State.Cwd
	if err := call.FS.Chdir(ctx, target); err != nil {
		return err
	}
	if call.FS.State.Env == nil {
		call.FS.State.Env = make(map[string]string)
	}
	call.FS.State.Env["OLDPWD"] = from
	if previous {
		return writeText(call.Stdout, call.FS.State.Cwd+"\n")
	}
	return nil
}

func ls(ctx context.Context, call *Call) error {
	options, targets, err := parseListingArgs(call.Args, "aA1ld", false)
	if err != nil {
		return err
	}
	long := options.flags['l']
	slices.Sort(targets)
	type operand struct {
		name  string
		entry scm.Entry
	}
	var dirs []operand
	var operandErrors []error
	printed := false
	for _, target := range targets {
		entry, err := call.FS.Stat(ctx, target)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			operandErrors = append(operandErrors, err)
			continue
		}
		if entry.Mode.IsDir() && !options.flags['d'] {
			dirs = append(dirs, operand{name: target, entry: entry})
			continue
		}
		if err := printListEntry(ctx, call, target, target, entry, long); err != nil {
			return err
		}
		printed = true
	}
	for _, dir := range dirs {
		entries, err := visibleEntries(ctx, call.FS, dir.name, options.flags['a'] || options.flags['A'])
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			operandErrors = append(operandErrors, err)
			continue
		}
		if len(targets) > 1 {
			if printed {
				if _, err := fmt.Fprintln(call.Stdout); err != nil {
					return err
				}
			}
			if _, err := fmt.Fprintf(call.Stdout, "%s:\n", dir.name); err != nil {
				return err
			}
		}
		printed = true
		if options.flags['a'] {
			// The C locale sorts . and .. bytewise with the other names, so
			// names such as +page.svelte precede them.
			parent, err := call.FS.Stat(ctx, path.Join(dir.name, ".."))
			if err != nil {
				return err
			}
			entries = append(entries, scm.Entry{Name: ".", Mode: dir.entry.Mode}, scm.Entry{Name: "..", Mode: parent.Mode})
			slices.SortStableFunc(entries, func(a, b scm.Entry) int { return strings.Compare(a.Name, b.Name) })
		}
		if long {
			// The total counts allocated blocks. Virtual files have no
			// allocation, so the total is always 0 (as for an empty directory).
			if _, err := fmt.Fprintln(call.Stdout, "total 0"); err != nil {
				return err
			}
		}
		for _, child := range entries {
			if err := printListEntry(ctx, call, path.Join(dir.name, child.Name), child.Name, child, long); err != nil {
				return err
			}
		}
	}
	return errors.Join(operandErrors...)
}

// printListEntry prints one ls line. The long format is the Unix mode string
// and the name, followed by " -> target" for a symbolic link.
func printListEntry(ctx context.Context, call *Call, target, name string, entry scm.Entry, long bool) error {
	if !long {
		_, err := fmt.Fprintln(call.Stdout, name)
		return err
	}
	line := unixMode(entry.Mode) + " " + name
	if entry.Mode.Type() == fs.ModeSymlink {
		link, err := call.FS.ReadBlob(ctx, target)
		if err != nil {
			return err
		}
		line += " -> " + string(link)
	}
	_, err := fmt.Fprintln(call.Stdout, line)
	return err
}

// unixMode formats a mode as ls -l does: a type character followed by the
// permission triplets, including set-ID and sticky bits.
func unixMode(mode fs.FileMode) string {
	var b strings.Builder
	switch {
	case mode.IsDir():
		b.WriteByte('d')
	case mode&fs.ModeSymlink != 0:
		b.WriteByte('l')
	case mode&fs.ModeNamedPipe != 0:
		b.WriteByte('p')
	case mode&fs.ModeSocket != 0:
		b.WriteByte('s')
	case mode&fs.ModeCharDevice != 0:
		b.WriteByte('c')
	case mode&fs.ModeDevice != 0:
		b.WriteByte('b')
	default:
		b.WriteByte('-')
	}
	special := [3]fs.FileMode{fs.ModeSetuid, fs.ModeSetgid, fs.ModeSticky}
	for i := range 3 {
		bits := mode.Perm() >> (6 - 3*i)
		for j, c := range "rw" {
			if bits&(4>>j) != 0 {
				b.WriteRune(c)
			} else {
				b.WriteByte('-')
			}
		}
		execute, set := bits&1 != 0, mode&special[i] != 0
		switch {
		case set && i == 2 && execute:
			b.WriteByte('t')
		case set && i == 2:
			b.WriteByte('T')
		case set && execute:
			b.WriteByte('s')
		case set:
			b.WriteByte('S')
		case execute:
			b.WriteByte('x')
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

func tree(ctx context.Context, call *Call) error {
	options, targets, err := parseListingArgs(call.Args, "ad", true)
	if err != nil {
		return err
	}
	for _, target := range targets {
		entry, err := call.FS.Stat(ctx, target)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintln(call.Stdout, target); err != nil {
			return err
		}
		if entry.Mode.IsDir() && options.maxDepth != 0 {
			if err := printTree(ctx, call, target, "", options, 1); err != nil {
				return err
			}
		}
	}
	return nil
}

func printTree(ctx context.Context, call *Call, target, prefix string, options listingOptions, depth int) error {
	entries, err := visibleEntries(ctx, call.FS, target, options.flags['a'])
	if err != nil {
		return err
	}
	if options.flags['d'] {
		filtered := entries[:0]
		for _, entry := range entries {
			if entry.Mode.IsDir() {
				filtered = append(filtered, entry)
			}
		}
		entries = filtered
	}
	for i, child := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		branch, indent := "├── ", "│   "
		if i == len(entries)-1 {
			branch, indent = "└── ", "    "
		}
		childPath := path.Join(target, child.Name)
		label := child.Name
		if child.Mode.Type() == fs.ModeSymlink {
			// tree shows a link's stored target and does not follow it.
			link, err := call.FS.ReadBlob(ctx, childPath)
			if err != nil {
				return err
			}
			label += " -> " + string(link)
		}
		if _, err := fmt.Fprintln(call.Stdout, prefix+branch+label); err != nil {
			return err
		}
		if child.Mode.IsDir() && (options.maxDepth < 0 || depth < options.maxDepth) {
			if err := printTree(ctx, call, childPath, prefix+indent, options, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

type listingOptions struct {
	flags    map[rune]bool
	maxDepth int
}

func parseListingArgs(args []string, allowed string, allowDepth bool) (listingOptions, []string, error) {
	options := listingOptions{flags: make(map[rune]bool), maxDepth: -1}
	var targets []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			targets = append(targets, args[i+1:]...)
			i = len(args)
		case allowDepth && arg == "-L":
			i++
			if i == len(args) {
				return options, nil, usageErrorf("-L requires a depth")
			}
			depth, err := parseDepth("-L", args[i])
			if err != nil {
				return options, nil, err
			}
			options.maxDepth = depth
		case strings.HasPrefix(arg, "--"):
			return options, nil, usageErrorf("unsupported option %q", arg)
		case len(arg) > 1 && strings.HasPrefix(arg, "-"):
			for _, flag := range arg[1:] {
				if !strings.ContainsRune(allowed, flag) {
					return options, nil, usageErrorf("unsupported option -%c", flag)
				}
				options.flags[flag] = true
			}
		default:
			targets = append(targets, arg)
		}
	}
	if len(targets) == 0 {
		targets = []string{"."}
	}
	return options, targets, nil
}

func find(ctx context.Context, call *Call) error {
	args := call.Args
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	var roots []string
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") && args[0] != "!" && args[0] != "(" {
		roots = append(roots, args[0])
		args = args[1:]
	}
	if len(roots) == 0 {
		roots = []string{"."}
	}
	var predicates []func(string, scm.Entry) bool
	var writeErr error
	printPath := func(target string, _ scm.Entry) bool {
		_, writeErr = fmt.Fprintln(call.Stdout, target)
		return writeErr == nil
	}
	explicitPrint := false
	minDepth, maxDepth := 0, -1
	for len(args) > 0 {
		option := args[0]
		args = args[1:]
		switch option {
		case "-print":
			predicates = append(predicates, printPath)
			explicitPrint = true
			continue
		case "-name", "-type", "-mindepth", "-maxdepth":
		default:
			return usageErrorf("unsupported expression %q", option)
		}
		if len(args) == 0 {
			return usageErrorf("%s requires an argument", option)
		}
		value := args[0]
		args = args[1:]
		switch option {
		case "-name":
			value = findNamePattern(value)
			withoutStars := strings.Trim(value, "*")
			matchRoot := withoutStars == "?" || (withoutStars == "" && value != "")
			predicates = append(predicates, func(target string, _ scm.Entry) bool {
				name := path.Base(target)
				// Unlike path.Match, find's basename pattern can match "/" with a wildcard.
				if name == "/" && matchRoot {
					return true
				}
				matched, _ := path.Match(value, name)
				return matched
			})
		case "-type":
			mode, err := findType(value)
			if err != nil {
				return err
			}
			predicates = append(predicates, func(_ string, entry scm.Entry) bool {
				return entry.Mode.Type() == mode
			})
		case "-mindepth", "-maxdepth":
			depth, err := parseDepth(option, value)
			if err != nil {
				return err
			}
			if option == "-mindepth" {
				minDepth = depth
			} else {
				maxDepth = depth
			}
		}
	}
	if !explicitPrint {
		predicates = append(predicates, printPath)
	}
	var operandErrors []error
	for _, root := range roots {
		err := walkPath(ctx, call.FS, root, func(target string, entry scm.Entry, depth int) error {
			if depth >= minDepth {
				for _, predicate := range predicates {
					if !predicate(target, entry) {
						break
					}
				}
			}
			if writeErr != nil {
				return writeErr
			}
			if maxDepth == depth && entry.Mode.IsDir() {
				return fs.SkipDir
			}
			return nil
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if writeErr != nil {
			return writeErr
		}
		if err != nil {
			operandErrors = append(operandErrors, err)
		}
	}
	return errors.Join(operandErrors...)
}

// find treats an unclosed "[" as a literal, including in wildcard patterns.
func findNamePattern(pattern string) string {
	converted := shellPattern(pattern)
	if _, err := path.Match(converted, ""); err == nil {
		return converted
	}
	var translated strings.Builder
	lastClose := strings.LastIndexByte(pattern, ']')
	for i := 0; i < len(pattern); i++ {
		char := pattern[i]
		if char == '[' && i > lastClose {
			translated.WriteByte('\\')
		}
		translated.WriteByte(char)
		if char == '\\' && i+1 < len(pattern) {
			i++
			translated.WriteByte(pattern[i])
		}
	}
	return shellPattern(translated.String())
}

func findType(value string) (fs.FileMode, error) {
	switch value {
	case "d":
		return fs.ModeDir, nil
	case "f":
		return 0, nil
	case "l":
		return fs.ModeSymlink, nil
	default:
		return 0, usageErrorf("unsupported file type %q", value)
	}
}

func parseDepth(option, value string) (int, error) {
	depth, err := strconv.Atoi(value)
	if err != nil || depth < 0 {
		return 0, usageErrorf("%s requires a non-negative integer, got %q", option, value)
	}
	return depth, nil
}

func visibleEntries(ctx context.Context, filesystem *vfs.FS, target string, includeHidden bool) ([]scm.Entry, error) {
	entries, err := filesystem.ReadDir(ctx, target)
	if err != nil || includeHidden {
		return entries, err
	}
	return slices.DeleteFunc(entries, func(entry scm.Entry) bool {
		return strings.HasPrefix(entry.Name, ".")
	}), nil
}

// walkPath visits the root and descendants in lexical order without following links.
// Returning fs.SkipDir prunes the current subtree. Descendant names extend the
// root as spelled, so "dir//" yields "dir//a", as find and ripgrep print.
func walkPath(ctx context.Context, filesystem *vfs.FS, root string, visit func(string, scm.Entry, int) error) error {
	return walkPathWithReadDir(ctx, filesystem, root, visit, filesystem.ReadDir)
}

func walkPathWithReadDir(ctx context.Context, filesystem *vfs.FS, root string, visit func(string, scm.Entry, int) error, readDir func(context.Context, string) ([]scm.Entry, error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	entry, err := filesystem.Stat(ctx, root)
	if err != nil {
		return err
	}
	var walk func(string, scm.Entry, int) error
	walk = func(target string, entry scm.Entry, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := visit(target, entry, depth)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == fs.SkipDir {
			return nil
		}
		if err != nil || !entry.Mode.IsDir() {
			return err
		}
		children, err := readDir(ctx, target)
		if err != nil {
			return err
		}
		for _, child := range children {
			childPath := target + "/" + child.Name
			if strings.HasSuffix(target, "/") {
				childPath = target + child.Name
			}
			if err := walk(childPath, child, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	return walk(root, entry, 0)
}
