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
	if len(args) != 0 && args[0] == "--" {
		args = args[1:]
	} else if len(args) > 0 && args[0] == "-" {
		return usageErrorf("previous-directory operand %q is unsupported", args[0])
	}
	if len(args) > 1 {
		return usageErrorf("expected at most one path")
	}
	target := "/"
	if len(args) == 1 {
		target = args[0]
		if target == "" {
			return nil
		}
	}
	return call.FS.Chdir(ctx, target)
}

func ls(ctx context.Context, call *Call) error {
	options, targets, err := parseListingArgs(call.Args, "aA1ld", false)
	if err != nil {
		return err
	}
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
		if err := printListEntry(call, target, entry, options.flags['l']); err != nil {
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
			for _, name := range []string{".", ".."} {
				if err := printListEntry(call, name, dir.entry, options.flags['l']); err != nil {
					return err
				}
			}
		}
		for _, child := range entries {
			if err := printListEntry(call, child.Name, child, options.flags['l']); err != nil {
				return err
			}
		}
	}
	return errors.Join(operandErrors...)
}

func printListEntry(call *Call, name string, entry scm.Entry, long bool) error {
	if long {
		_, err := fmt.Fprintf(call.Stdout, "%s %s\n", entry.Mode, name)
		return err
	}
	_, err := fmt.Fprintln(call.Stdout, name)
	return err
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
		if _, err := fmt.Fprintln(call.Stdout, prefix+branch+child.Name); err != nil {
			return err
		}
		if child.Mode.IsDir() && (options.maxDepth < 0 || depth < options.maxDepth) {
			if err := printTree(ctx, call, path.Join(target, child.Name), prefix+indent, options, depth+1); err != nil {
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
// Returning fs.SkipDir prunes the current subtree.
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
			childPath := strings.TrimRight(target, "/") + "/" + child.Name
			if err := walk(childPath, child, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	return walk(root, entry, 0)
}
