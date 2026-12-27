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

// A rename changes the path used for relative file access immediately.
// Each shell retains its own cached pwd and its independently assignable
// PWD variable. pwd -P refreshes the cache if its old path disappeared.
func (r *runner) rememberMovedCwd(env map[string]string, oldCwd string) {
	if r == nil {
		return
	}
	if r.logicalCwd == "" {
		r.logicalCwd = oldCwd
	}
	if _, explicit := env["PWD"]; !explicit && !r.localPWD {
		env["PWD"] = oldCwd
	}
}

func directoryOptions(args []string) (bool, []string, error) {
	physical := false
	for len(args) > 0 && len(args[0]) > 1 && args[0][0] == '-' && args[0] != "--" {
		if strings.Trim(args[0][1:], "LP") != "" {
			return false, nil, usageErrorf("unsupported option %q", args[0])
		}
		physical = strings.HasSuffix(args[0], "P")
		args = args[1:]
	}
	return physical, args, nil
}

// Bash's physical path calculation can still resolve the old spelling
// when a rename is followed by recreation of the old path. Stat never
// traverses a virtual symlink. Discard the cache for links as well.
func usablePwdPath(ctx context.Context, call *Call, name string) bool {
	entry, err := call.FS.Stat(ctx, name)
	return err == nil && entry.Mode.Type() != fs.ModeSymlink
}

// Bash resolves the display path component by component. An old name
// replaced by a regular file still exists for "." and "..", but a missing
// component invalidates the cache even if ".." would remove it. Only the
// display path uses these rules. The actual chdir checks the original name.
func physicalCdDisplay(ctx context.Context, call *Call, dir, name string) string {
	for part := range strings.SplitSeq(name, "/") {
		switch part {
		case "", ".":
		case "..":
			if !usablePwdPath(ctx, call, dir) {
				return ""
			}
			dir = path.Dir(dir)
		default:
			dir = path.Join(dir, part)
		}
	}
	if usablePwdPath(ctx, call, dir) {
		return dir
	}
	return ""
}

func pwd(ctx context.Context, call *Call) error {
	physical, args, err := directoryOptions(call.Args)
	if err != nil {
		return err
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) > 0 {
		return usageErrorf("unexpected argument %q", args[0])
	}
	dir := call.FS.State.Cwd
	if r := call.shell; r != nil && r.logicalCwd != "" {
		if physical && !usablePwdPath(ctx, call, r.logicalCwd) {
			r.logicalCwd = ""
		} else {
			dir = r.logicalCwd
		}
	}
	_, err = fmt.Fprintln(call.Stdout, dir)
	return err
}

func cd(ctx context.Context, call *Call) error {
	physical, args, err := directoryOptions(call.Args)
	if err != nil {
		return err
	}
	if len(args) != 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) > 1 {
		return usageErrorf("expected at most one path")
	}
	// In Bash, "-" selects OLDPWD even after the option terminator.
	previous := len(args) == 1 && args[0] == "-"
	env := call.FS.State.Env
	fail := func(message string) error {
		if call.Stderr == nil {
			return errors.New(message)
		}
		if err := writeText(call.Stderr, fmt.Sprintf("%s: cd: %s\n", call.bashLocation(), message)); err != nil {
			return err
		}
		return Exit(1)
	}
	var target string
	switch {
	case previous:
		oldpwd, ok := env["OLDPWD"]
		if !ok {
			return fail("OLDPWD not set")
		}
		target = oldpwd
	case len(args) == 1:
		target = args[0]
	default:
		home, ok := env["HOME"]
		if !ok {
			return fail("HOME not set")
		}
		target = home
	}
	// An uninitialized local PWD hides the implicit working directory.
	// Preserve its unset state in OLDPWD, since cd - accepts an empty value.
	e := expansion{fs: call.FS, localPWD: call.shell != nil && call.shell.localPWD}
	from, fromSet := e.lookupParameter("PWD")
	search := ""
	first, _, _ := strings.Cut(target, "/")
	if !previous && len(args) == 1 && !path.IsAbs(target) && first != "." && first != ".." {
		search = env["CDPATH"]
	}
	found, err := cdSearch(ctx, call, search, target, physical)
	if err != nil {
		// A missing entry may be below a regular file. Resolve the
		// failing operand, including any cached directory prefix.
		if failed, ok := err.(*fs.PathError); ok && errors.Is(err, fs.ErrNotExist) {
			if _, lookup := call.statEditPath(ctx, failed.Path); lookup != nil {
				err = lookup
			}
		}
		if ctx.Err() != nil || isLimitError(err) {
			return err
		}
		reason, _ := linuxError(err)
		return fail(target + ": " + reason)
	}
	if env == nil {
		env = make(map[string]string)
		call.FS.State.Env = env
	}
	if fromSet {
		env["OLDPWD"] = from
	} else {
		delete(env, "OLDPWD")
	}
	// A cached display path and an uninitialized local both need an
	// explicit value. Otherwise PWD defaults to the new working directory.
	if call.shell != nil && call.shell.logicalCwd != "" {
		env["PWD"] = call.shell.logicalCwd
	} else if e.localPWD {
		env["PWD"] = call.FS.State.Cwd
	} else {
		delete(env, "PWD")
	}
	delete(call.temporaryAssignments, "PWD")
	delete(call.temporaryAssignments, "OLDPWD")
	if previous {
		return writeText(call.Stdout, target+"\n")
	}
	if found != "" {
		return writeText(call.Stdout, found+"\n")
	}
	return nil
}

// Logical cd tries a relative name under the shell's cached directory
// first. If that lookup fails, Bash falls back to the actual directory.
// Physical cd always uses the actual directory for the change itself.
func changeDirectory(ctx context.Context, call *Call, name string, physical bool) error {
	r := call.shell
	if name == "" {
		// Logical cd resolves an empty operand to the cached directory
		// itself. Unlike ".", it cannot fall back to a relative chdir.
		if physical {
			return fs.ErrNotExist
		}
		name = call.FS.State.Cwd
		if r != nil && r.logicalCwd != "" {
			name = r.logicalCwd
		}
	}
	var display string
	var logicalErr error
	if r != nil && r.logicalCwd != "" && !path.IsAbs(name) {
		if physical {
			display = physicalCdDisplay(ctx, call, r.logicalCwd, name)
		} else {
			logical := strings.TrimSuffix(r.logicalCwd, "/") + "/" + name
			logicalErr = call.FS.Chdir(ctx, logical)
			if logicalErr == nil {
				r.logicalCwd = ""
				return nil
			}
			if ctx.Err() != nil || isLimitError(logicalErr) {
				return logicalErr
			}
		}
	}
	if err := call.FS.Chdir(ctx, name); err != nil {
		// If both attempts fail, Bash diagnoses the logical attempt.
		if logicalErr != nil && ctx.Err() == nil && !isLimitError(err) {
			return logicalErr
		}
		return err
	}
	if r != nil {
		r.logicalCwd = display
	}
	return nil
}

// Bash expands tildes when searching CDPATH even when a quoted assignment
// preserved them. Resolve only names supplied by this shell's variables.
func cdPathBase(call *Call, base string) string {
	if base == "" {
		return "."
	}
	prefix, _, _ := strings.Cut(base, "/")
	var variable string
	switch prefix {
	case "~":
		variable = "HOME"
	case "~+":
		variable = "PWD"
	case "~-":
		variable = "OLDPWD"
	default:
		return base
	}
	e := expansion{fs: call.FS, localPWD: call.shell != nil && call.shell.localPWD}
	if dir, ok := e.lookupParameter(variable); ok {
		return dir + base[len(prefix):]
	}
	return base
}

// Bash tries CDPATH entries in order, then the original path. Only
// successful lookups through a nonempty entry print the new directory.
// With -P the printed path preserves the spelling of the successful lookup.
func cdSearch(ctx context.Context, call *Call, search, target string, physical bool) (string, error) {
	if search != "" {
		for base := range strings.SplitSeq(search, ":") {
			if call.shell != nil {
				if err := call.shell.budget.take(ctx); err != nil {
					return "", err
				}
			}
			// Keep parent components for the VFS to check.
			name := target
			if dir := cdPathBase(call, base); dir != "" {
				name = strings.TrimSuffix(dir, "/") + "/" + target
			}
			if err := changeDirectory(ctx, call, name, physical); err == nil {
				if base == "" {
					return "", nil
				}
				if physical {
					return name, nil
				}
				return call.FS.State.Cwd, nil
			} else if ctx.Err() != nil {
				return "", ctx.Err()
			}
		}
	}
	return "", changeDirectory(ctx, call, target, physical)
}

func ls(ctx context.Context, call *Call) error {
	options, targets, err := parseListingArgs(call.Args, "aA1ld", false)
	if err != nil {
		return err
	}
	long := options.flags['l']
	slices.Sort(targets)
	type operand struct {
		name, resolved string
		entry          scm.Entry
	}
	var dirs []operand
	var operandErrors []error
	printed := false
	for _, target := range targets {
		resolved, entry, err := listingPath(ctx, call.FS, target, !long && !options.flags['d'])
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			operandErrors = append(operandErrors, call.fileDiagnostic("ls", target, err))
			continue
		}
		if entry.Mode.IsDir() && !options.flags['d'] {
			dirs = append(dirs, operand{name: target, resolved: resolved, entry: entry})
			continue
		}
		if err := printListEntry(ctx, call, resolved, target, entry, long); err != nil {
			return err
		}
		printed = true
	}
	for _, dir := range dirs {
		entries, err := visibleEntries(ctx, call.FS, dir.resolved, options.flags['a'] || options.flags['A'])
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			operandErrors = append(operandErrors, call.fileDiagnostic("ls", dir.name, err))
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
			parent, err := call.FS.Stat(ctx, path.Join(dir.resolved, ".."))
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
			if err := printListEntry(ctx, call, path.Join(dir.resolved, child.Name), child.Name, child, long); err != nil {
				return err
			}
		}
	}
	if len(operandErrors) == 0 {
		return nil
	}
	if call.Stderr == nil {
		return errors.Join(operandErrors...)
	}
	for _, err := range operandErrors {
		if _, writeErr := fmt.Fprintf(call.Stderr, "ls: %v\n", err); writeErr != nil {
			return writeErr
		}
	}
	return Exit(2)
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
	options, targets, err := parseListingArgs(call.Args, "adnN", true)
	if err != nil {
		return err
	}
	var counts treeCounts
	options.byteNames = !usesUTF8Locale(call.FS.State.Env)
	options.ascii = options.byteNames
	if options.charset != "" {
		options.ascii = !strings.EqualFold(options.charset, "UTF-8") && !strings.EqualFold(options.charset, "UTF8")
	}
	var status error
	for _, target := range targets {
		resolved, entry, err := listingPath(ctx, call.FS, target, true)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			status = Exit(2)
		} else if !entry.Mode.IsDir() {
			counts.files++
		}
		if err != nil || !entry.Mode.IsDir() {
			if _, err := fmt.Fprintf(call.Stdout, "%s  [error opening dir]\n", options.treeName(target)); err != nil {
				return err
			}
			continue
		}
		if _, err := fmt.Fprintln(call.Stdout, options.treeName(target)); err != nil {
			return err
		}
		if err := counts.printTree(ctx, call, resolved, "", options, 1); err != nil {
			return err
		}
	}
	if !options.noReport {
		dirs, files := "directories", "files"
		if counts.dirs == 1 {
			dirs = "directory"
		}
		if counts.files == 1 {
			files = "file"
		}
		report := fmt.Sprintf("\n%d %s", counts.dirs, dirs)
		if !options.flags['d'] {
			report += fmt.Sprintf(", %d %s", counts.files, files)
		}
		if err := writeText(call.Stdout, report+"\n"); err != nil {
			return err
		}
	}
	return status
}

func (o listingOptions) treeName(name string) string {
	if o.flags['N'] {
		return name
	}
	var out strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		if o.byteNames {
			switch c {
			case ' ', '\\':
				out.WriteByte('\\')
				out.WriteByte(c)
				continue
			case '\a', '\b', '\f', '\n', '\r', '\t', '\v':
				out.WriteString(strconv.QuoteRune(rune(c))[1:3])
				continue
			}
		}
		if c < 32 || c == 127 || o.byteNames && c >= 128 {
			fmt.Fprintf(&out, "\\%03o", c)
		} else {
			out.WriteByte(c)
		}
	}
	return out.String()
}

type treeCounts struct{ dirs, files int }

func (counts *treeCounts) printTree(ctx context.Context, call *Call, target, prefix string, options listingOptions, depth int) error {
	entries, err := visibleEntries(ctx, call.FS, target, options.flags['a'])
	if err != nil {
		return err
	}
	// tree counts a link to a directory as a directory without following
	// the link during descent. It also counts nonempty top-level operands.
	filtered := entries[:0]
	for _, entry := range entries {
		dir := entry.Mode.IsDir()
		if entry.Mode.Type() == fs.ModeSymlink {
			_, dest, err := resolveTextPath(ctx, call.FS, path.Join(target, entry.Name))
			dir = err == nil && dest.Mode.IsDir()
		}
		if dir {
			counts.dirs++
		} else if options.flags['d'] {
			continue
		} else {
			counts.files++
		}
		filtered = append(filtered, entry)
	}
	entries = filtered
	if depth == 1 && len(entries) > 0 {
		counts.dirs++
	}
	for i, child := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		branch, indent := "├── ", "│   "
		if options.ascii {
			branch, indent = "|-- ", "|   "
		}
		if i == len(entries)-1 {
			branch, indent = "└── ", "    "
			if options.ascii {
				branch = "`-- "
			}
		}
		childPath := path.Join(target, child.Name)
		label := options.treeName(child.Name)
		if child.Mode.Type() == fs.ModeSymlink {
			// tree shows a link's stored target and does not follow it.
			link, err := call.FS.ReadBlob(ctx, childPath)
			if err != nil {
				return err
			}
			label += " -> " + options.treeName(string(link))
		}
		if _, err := fmt.Fprintln(call.Stdout, prefix+branch+label); err != nil {
			return err
		}
		if child.Mode.IsDir() && (options.maxDepth < 0 || depth < options.maxDepth) {
			if err := counts.printTree(ctx, call, childPath, prefix+indent, options, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

type listingOptions struct {
	flags                      map[rune]bool
	maxDepth                   int
	noReport, ascii, byteNames bool
	charset                    string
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
		case allowDepth && arg == "--noreport":
			options.noReport = true
		case allowDepth && arg == "--charset":
			i++
			if i == len(args) {
				return options, nil, usageErrorf("--charset requires a charset")
			}
			options.charset = args[i]
		case allowDepth && arg == "-L":
			i++
			if i == len(args) {
				return options, nil, usageErrorf("-L requires a depth")
			}
			depth, err := parseDepth("-L", args[i])
			if err != nil {
				return options, nil, err
			}
			if depth == 0 {
				return options, nil, usageErrorf("Invalid level, must be greater than 0")
			}
			options.maxDepth = depth
		case strings.HasPrefix(arg, "--"):
			return options, nil, usageErrorf("unsupported option %q", arg)
		case len(arg) > 1 && strings.HasPrefix(arg, "-"):
			for _, flag := range arg[1:] {
				if !strings.ContainsRune(allowed, flag) {
					return options, nil, usageErrorf("unsupported option -%c", flag)
				}
				switch flag {
				case 'a':
					delete(options.flags, 'A')
				case 'A':
					delete(options.flags, 'a')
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
		children, err := filesystem.ReadDir(ctx, target)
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
