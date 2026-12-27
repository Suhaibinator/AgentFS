package shell

import (
	"bytes"
	"context"
	"crypto/sha1" // Git's default blob IDs, used only for patch display.
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

type gitDiffOptions struct {
	cached, quiet, exitCode, nul bool
	names                        string // --name-only or --name-status
	contextLines                 int
	literals                     map[string]bool // true if a file may match too
	globs                        []gitPathspec
	statusFilter                 gitDiffFilter
}

// Git combines repeated filters. Uppercase classes select changes, lowercase
// classes remove them, and '*' makes the selection all-or-none.
type gitDiffFilter struct {
	include, exclude uint32
	all              bool
}

func (f *gitDiffFilter) add(value string) error {
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case c == '*':
			f.all = true
		case strings.IndexByte("ACDMRTUXB", c) >= 0:
			f.include |= 1 << (c - 'A')
		case strings.IndexByte("acdmrtuxb", c) >= 0:
			f.exclude |= 1 << (c - 'a')
		default:
			return fmt.Errorf("unknown change class '%s' in --diff-filter=%s", value[i:i+1], value)
		}
	}
	return nil
}

func (f gitDiffFilter) matches(delta gitDelta) bool {
	if f == (gitDiffFilter{}) {
		return true
	}
	change := byte('R')
	if delta.from == "" {
		change = gitChange(delta.old, delta.new)
	}
	class := uint32(1) << (change - 'A')
	if f.include == 0 && !f.all {
		return f.exclude&class == 0
	}
	// A zero mask after subtraction (e.g. "Mm") disables Git's filter.
	mask := f.include &^ f.exclude
	return mask == 0 && !f.all || mask&class != 0
}

func (r gitRepo) parseDiff(ctx context.Context, args []string) (gitDiffOptions, error) {
	opts := gitDiffOptions{contextLines: 3}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "--cached", "--staged":
			opts.cached = true
		case "--name-only", "--name-status":
			if opts.names != "" && opts.names != arg {
				return opts, r.fatal(128, "fatal: options '--name-only', '--name-status', '--check', and '-s' cannot be used together\n")
			}
			opts.names = arg
		case "-z":
			opts.nul = true
		case "--quiet":
			opts.quiet = true
		case "--exit-code":
			opts.exitCode = true
		case "-U", "--unified":
			// Without an attached count, leave the current context unchanged.
		case "--":
			opts.literals = make(map[string]bool)
			for _, name := range args[i+1:] {
				if err := ctx.Err(); err != nil {
					return opts, err
				}
				if name == "" {
					return opts, r.fatal(128, "fatal: empty string is not a valid pathspec. please use . instead if you meant to match all paths\n")
				}
				if strings.HasPrefix(name, ":") {
					return opts, fmt.Errorf("unsupported git diff pathspec %q. Prefix a literal relative path with ./", name)
				}
				spec, err := r.pathspec(name)
				if err != nil {
					return opts, err
				}
				if spec.pattern != nil {
					opts.globs = append(opts.globs, spec)
					continue
				}
				opts.literals[spec.literal] = opts.literals[spec.literal] || !spec.directoryOnly
			}
			return opts, nil
		default:
			if value, attached := strings.CutPrefix(arg, "--diff-filter="); attached || arg == "--diff-filter" {
				if !attached {
					i++
					if i == len(args) {
						return opts, r.fatal(129, "error: option `diff-filter' requires a value\n")
					}
					value = args[i]
				}
				if err := opts.statusFilter.add(value); err != nil {
					return opts, r.fatal(129, "error: %v\n", err)
				}
				continue
			}
			value, ok := strings.CutPrefix(arg, "-U")
			if !ok {
				value, ok = strings.CutPrefix(arg, "--unified=")
			}
			if !ok {
				return opts, gitArgumentError("diff", args, gitDiffForm)
			}
			n, err := strconv.Atoi(value)
			if err != nil || n < 0 {
				return opts, r.fatal(129, "error: --unified expects a numerical value\n")
			}
			opts.contextLines = n
		}
	}
	return opts, nil
}

// Index literal pathspecs so a list of filenames from xargs doesn't require
// comparing every changed path against every filename.
func (opts gitDiffOptions) matchesLiteral(p string) bool {
	if len(opts.literals) == 0 {
		return false
	}
	if opts.literals[p] {
		return true
	}
	for dir := path.Dir(p); ; dir = path.Dir(dir) {
		if _, ok := opts.literals[dir]; ok {
			return true
		}
		if dir == "/" || dir == "." {
			return false
		}
	}
}

// Filter before sorting, reading file contents and detecting renames. When
// only a rename's destination is selected, Git shows an addition.
func (opts gitDiffOptions) filter(ctx context.Context, paths map[string]vfs.Node) error {
	if len(opts.literals) == 0 && len(opts.globs) == 0 {
		return nil
	}
candidates:
	for p := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		if opts.matchesLiteral(p) {
			continue
		}
		for _, glob := range opts.globs {
			if err := ctx.Err(); err != nil {
				return err
			}
			if glob.matches(p) {
				continue candidates
			}
		}
		delete(paths, p)
	}
	return nil
}

func (r gitRepo) diff(ctx context.Context, args []string) error {
	opts, err := r.parseDiff(ctx, args)
	if err != nil {
		return err
	}
	var paths map[string]vfs.Node
	if opts.cached {
		paths = r.index()
	} else {
		paths = r.candidates(r.root)
	}
	if err := opts.filter(ctx, paths); err != nil {
		return err
	}
	changed := false
	attrs := r.diffAttributes()
	emit := func(delta gitDelta) error {
		if opts.quiet {
			return Exit(1)
		}
		changed = true
		if opts.names != "" {
			return opts.printName(r.call.Stdout, delta)
		}
		return attrs.patch(ctx, r.call.Stdout, delta, opts.contextLines)
	}
	var pending []gitDelta
	for _, p := range gitPaths(paths) {
		if err := ctx.Err(); err != nil {
			return err
		}
		delta, err := r.diffDelta(ctx, p, opts.cached)
		if err != nil {
			return err
		}
		if gitChange(delta.old, delta.new) == ' ' {
			continue
		}
		if opts.quiet && opts.statusFilter == (gitDiffFilter{}) {
			return Exit(1)
		}
		// Rename detection and all-or-none output need the entire set.
		// Otherwise stream unstaged changes as they are read.
		if opts.cached || opts.statusFilter.all && !opts.quiet {
			pending = append(pending, delta)
		} else if opts.statusFilter.matches(delta) {
			if err := emit(delta); err != nil {
				return err
			}
		}
	}
	if len(pending) != 0 {
		if err := r.emitRenamed(ctx, pending, opts.statusFilter, emit); err != nil {
			return err
		}
	}
	if opts.exitCode && changed {
		return Exit(1)
	}
	return nil
}

// diffDelta reads just the two snapshots being compared. In particular,
// checking unstaged edits to an indexed path needs no HEAD blob.
func (r gitRepo) diffDelta(ctx context.Context, p string, cached bool) (gitDelta, error) {
	delta := gitDelta{path: r.relative(p)}
	node, staged := r.call.FS.State.Index[p]
	var err error
	if cached || !staged {
		delta.old, err = r.base(ctx, p)
	} else {
		delta.old, err = r.nodeFile(node)
	}
	if err != nil {
		return gitDelta{}, err
	}
	if cached {
		delta.new, err = r.nodeFile(node)
	} else if delta.old.found {
		delta.new, err = r.work(ctx, p)
	}
	return delta, err
}

func (opts gitDiffOptions) printName(out io.Writer, delta gitDelta) error {
	sep, end := "\t", "\n"
	name := gitQuotePath
	if opts.nul {
		sep, end = "\x00", "\x00"
		name = func(s string) string { return s }
	}
	if opts.names == "--name-only" {
		return writeText(out, name(delta.path)+end)
	}
	if delta.from != "" {
		status := fmt.Sprintf("R%03d", delta.score*100/gitMaxScore)
		return writeText(out, status+sep+name(delta.from)+sep+name(delta.path)+end)
	}
	return writeText(out, string(gitChange(delta.old, delta.new))+sep+name(delta.path)+end)
}

// showRef returns the revision to look up, plus its commit ID if already
// resolved. The checked-out branch names HEAD, including local commits.
// Unlike checkout, show tries qualified refs before literal names, and
// tags before branches, even for a name resembling an abbreviated hash.
func (r gitRepo) showRef(ctx context.Context, ref string) (string, string, error) {
	if ref == "HEAD" || (len(ref) == 40 || len(ref) == 64) && gitHex(ref) {
		return ref, "", nil
	}
	warn := func(ambiguous bool) error {
		if !ambiguous && ref != r.mount.Branch {
			// A failed check for a literal branch affects only the warning.
			if _, err := r.provider.Resolve(ctx, r.mount.Repository, "refs/heads/"+ref); err != nil {
				return ctx.Err()
			}
		}
		return r.warnAmbiguous(ref)
	}
	branch, qualifiedBranch := gitQualifiedName(ref, "heads/")
	if qualifiedBranch {
		name := ref
		var id string
		var err error
		if branch == r.mount.Branch {
			name = "HEAD"
		} else {
			id, err = r.provider.Resolve(ctx, r.mount.Repository, "refs/heads/"+branch)
		}
		if err == nil {
			_, literalTag, _ := r.tagCommit(ctx, ref)
			return name, id, warn(literalTag)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", "", err
		}
	}
	tag, found, err := r.tagTarget(ctx, ref)
	if err != nil {
		return "", "", err
	}
	if found {
		return ref, tag.commit, warn(tag.ambiguous)
	}
	if ref == r.mount.Branch {
		return "HEAD", "", nil
	}
	if _, qualifiedTag := gitQualifiedName(ref, "tags/"); !qualifiedTag && !qualifiedBranch {
		if !strings.HasPrefix(ref, "refs/") {
			return ref, "", nil
		}
		// Let providers resolve any other namespace they support first.
		if id, err := r.provider.Resolve(ctx, r.mount.Repository, ref); !errors.Is(err, fs.ErrNotExist) {
			return ref, id, err
		}
	}
	// The qualified ref did not exist. Try a branch named literally.
	return "refs/heads/" + ref, "", nil
}

func (r gitRepo) show(ctx context.Context, args []string) error {
	if len(args) > 1 || (len(args) == 1 && strings.HasPrefix(args[0], "-")) {
		return gitArgumentError("show", args, "git show HEAD or git show HEAD:<file>")
	}
	spec := "HEAD"
	if len(args) == 1 {
		spec = args[0]
	}
	ref, file, hasFile := strings.Cut(spec, ":")
	if ref == "" {
		if !hasFile {
			return fmt.Errorf("empty git show revision. Use git show HEAD")
		}
		return fmt.Errorf("unsupported git show index object %q. Use git show HEAD:<path> for a committed file or git diff --cached for staged changes", args[0])
	}
	if ref == "@" || strings.ContainsAny(ref, "~^") || strings.Contains(ref, "@{") || strings.Contains(ref, "..") {
		return fmt.Errorf("unsupported git show revision %q. Use git log -n 5 to find a commit ID, then git show <commit>", ref)
	}
	// A trailing slash requires the object to be a tree.
	wantTree := false
	if hasFile {
		if strings.HasSuffix(file, "/.") || strings.HasPrefix(file, "/") {
			return fmt.Errorf("invalid Git object path %q. Use git show HEAD:<file>", file)
		}
		wantTree = strings.HasSuffix(file, "/")
		if strings.HasPrefix(file, "./") || strings.HasPrefix(file, "../") {
			absolute := r.call.FS.Abs(file)
			if !gitWithin(absolute, r.root) {
				return fmt.Errorf("Git object path outside mount %q. Use git show HEAD:<file> with a mount-relative file", file)
			}
			file = r.relative(absolute)
		}
		file = strings.TrimSuffix(file, "/")
		if file != "" && (!fs.ValidPath(file) || file == "." || strings.ContainsRune(file, 0)) {
			return fmt.Errorf("invalid Git object path %q. Use git show HEAD:<file>", file)
		}
	}
	ref, resolvedID, err := r.showRef(ctx, ref)
	if err != nil {
		return err
	}
	state := r.call.FS.State
	pending := state.Pending[r.root]
	localIndex := -1
	for i, p := range slices.Backward(pending) {
		if (ref == "HEAD" && i == len(pending)-1) || (resolvedID == "" && ref != "HEAD" && strings.HasPrefix(p.ID, ref)) {
			if localIndex >= 0 {
				return fmt.Errorf("ambiguous commit %q", ref)
			}
			localIndex = i
		}
	}
	if localIndex >= 0 {
		commit := pending[localIndex]
		if hasFile {
			target := path.Join(r.root, file)
			if file != "" {
				item, err := r.localFile(ctx, pending[:localIndex+1], target)
				if err != nil {
					return err
				}
				if item.found {
					if wantTree {
						return fmt.Errorf("path %q is not a tree in %s", file, ref)
					}
					_, err = r.call.Stdout.Write(item.data)
					return err
				}
			}
			entries, err := r.localTree(ctx, pending[:localIndex+1], target)
			if err != nil {
				return err
			}
			if len(entries) == 0 && file != "" {
				return fmt.Errorf("path %q does not exist in %s", file, ref)
			}
			return r.printTreeObject(spec, entries)
		}
		if err := r.printCommit(commit.ID, commit.Message, nil, r.localAuthor(commit), false); err != nil {
			return err
		}
		var deltas []gitDelta
		for _, p := range gitPaths(commit.Changes) {
			old, err := r.localFile(ctx, pending[:localIndex], p)
			if err != nil {
				return err
			}
			new, err := r.nodeFile(commit.Changes[p])
			if err != nil {
				return err
			}
			deltas = append(deltas, gitDelta{path: r.relative(p), old: old, new: new})
		}
		return r.showPatches(ctx, deltas)
	}
	id := r.mount.Commit
	if resolvedID != "" {
		id = resolvedID
	} else if ref != "HEAD" {
		id, err = r.provider.Resolve(ctx, r.mount.Repository, ref)
		if err != nil {
			return err
		}
	}
	if hasFile {
		isTree := file == ""
		if !isTree {
			parent := path.Dir(file)
			if parent == "." {
				parent = ""
			}
			entry, found, err := scm.LookupEntry(ctx, r.provider, r.mount.Repository, id, parent, path.Base(file))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			isTree = found && entry.Mode.IsDir()
		}
		if isTree {
			entries, err := r.provider.ReadDir(ctx, r.mount.Repository, id, file)
			if err != nil {
				return err
			}
			tree := make(map[string]fs.FileMode, len(entries))
			for _, entry := range entries {
				tree[entry.Name] = entry.Mode
			}
			return r.printTreeObject(spec, tree)
		}
		if wantTree {
			return fmt.Errorf("path %q is not a tree in %s", file, ref)
		}
		data, err := r.provider.ReadFile(ctx, r.mount.Repository, id, file)
		if err != nil {
			return err
		}
		_, err = r.call.Stdout.Write(data)
		return err
	}
	commits, err := r.provider.Log(ctx, r.mount.Repository, id, 1)
	if err != nil {
		return err
	}
	if len(commits) == 0 || commits[0].ID != id {
		return fmt.Errorf("commit %q not found", ref)
	}
	commit := commits[0]
	if err := r.printCommit(commit.ID, commit.Message, commit.Parents, commit.Author, false); err != nil {
		return err
	}
	// Git shows a merge as a dense combined diff (--cc).
	if len(commit.Parents) > 1 {
		return r.showCombined(ctx, commit.Parents, id)
	}
	parent := ""
	if len(commit.Parents) > 0 {
		parent = commit.Parents[0]
	}
	var deltas []gitDelta
	if err := r.treeDeltas(ctx, parent, id, "", &deltas); err != nil {
		return err
	}
	slices.SortFunc(deltas, func(a, b gitDelta) int { return strings.Compare(a.path, b.path) })
	return r.showPatches(ctx, deltas)
}

// showPatches prints a commit's patches after the blank line that ends its
// message, as git show does when the commit changes files.
func (r gitRepo) showPatches(ctx context.Context, deltas []gitDelta) error {
	var patches bytes.Buffer
	if err := r.printPatches(ctx, &patches, deltas); err != nil {
		return err
	}
	if patches.Len() == 0 {
		return nil
	}
	if err := writeText(r.call.Stdout, "\n"); err != nil {
		return err
	}
	_, err := r.call.Stdout.Write(patches.Bytes())
	return err
}

// printTreeObject lists a tree as git show does: the object name, a blank
// line, then each entry in Git tree order with a slash after directories.
// Names are printed as stored, without quoting.
func (r gitRepo) printTreeObject(spec string, entries map[string]fs.FileMode) error {
	names := make([]string, 0, len(entries))
	for name, mode := range entries {
		if mode.IsDir() {
			name += "/"
		}
		names = append(names, name)
	}
	sort.Strings(names)
	var text strings.Builder
	fmt.Fprintf(&text, "tree %s\n\n", spec)
	for _, name := range names {
		directory := strings.HasSuffix(name, "/")
		name = strings.TrimSuffix(name, "/")
		text.WriteString(name)
		if directory {
			text.WriteByte('/')
		}
		text.WriteByte('\n')
	}
	_, err := io.WriteString(r.call.Stdout, text.String())
	return err
}

// localTree lists a directory in the snapshot after the given unpublished
// commits. Git has no empty directories, so a directory whose files were all
// deleted disappears.
func (r gitRepo) localTree(ctx context.Context, commits []vfs.LocalCommit, dir string) (map[string]fs.FileMode, error) {
	out := make(map[string]fs.FileMode)
	entries, err := r.provider.ReadDir(ctx, r.mount.Repository, r.mount.Commit, r.relative(dir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, entry := range entries {
		out[entry.Name] = entry.Mode
	}
	prefix := strings.TrimSuffix(dir, "/") + "/"
	check := make(map[string]bool)
	for _, commit := range commits {
		// Apply deletions before additions so a replacement in one commit wins.
		for _, deletions := range []bool{true, false} {
			for p, node := range commit.Changes {
				rest, ok := strings.CutPrefix(p, prefix)
				if !ok || rest == "" || (node.Kind == vfs.Delete) != deletions {
					continue
				}
				first, _, nested := strings.Cut(rest, "/")
				switch {
				case deletions && nested:
					check[first] = true
				case deletions:
					delete(out, first)
				case nested:
					if !out[first].IsDir() {
						out[first] = fs.ModeDir | 0o755
					}
				default:
					out[first] = node.Mode
				}
			}
		}
	}
	for name := range check {
		if !out[name].IsDir() {
			continue
		}
		children, err := r.localTree(ctx, commits, path.Join(dir, name))
		if err != nil {
			return nil, err
		}
		if len(children) == 0 {
			delete(out, name)
		}
	}
	return out, nil
}

func (r gitRepo) localFile(ctx context.Context, commits []vfs.LocalCommit, p string) (gitFile, error) {
	for _, commit := range slices.Backward(commits) {
		if node, ok := commit.Changes[p]; ok {
			return r.nodeFile(node)
		}
	}
	entry, found, err := scm.LookupEntry(ctx, r.provider, r.mount.Repository, r.mount.Commit, r.relative(path.Dir(p)), path.Base(p))
	if errors.Is(err, fs.ErrNotExist) {
		return gitFile{}, nil
	}
	if err != nil || !found {
		return gitFile{}, err
	}
	return r.remoteFile(ctx, r.mount.Commit, r.relative(p), entry)
}

func (r gitRepo) remoteFile(ctx context.Context, commit, p string, entry scm.Entry) (gitFile, error) {
	if entry.Name == "" || entry.Mode.IsDir() {
		return gitFile{}, nil
	}
	if entry.Mode.Type() == fs.ModeIrregular {
		return gitFile{mode: entry.Mode, found: true}, nil
	}
	data, err := r.provider.ReadFile(ctx, r.mount.Repository, commit, p)
	return gitFile{data, entry.Mode, true}, err
}

// treeDeltas collects the file changes between two commits below dir.
func (r gitRepo) treeDeltas(ctx context.Context, parent, commit, dir string, deltas *[]gitDelta) error {
	list := func(ref string) ([]scm.TreeEntry, error) {
		if ref == "" {
			return nil, nil
		}
		entries, err := scm.ListTree(ctx, r.provider, r.mount.Repository, ref, dir)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return entries, err
	}
	oldEntries, err := list(parent)
	if err != nil {
		return err
	}
	newEntries, err := list(commit)
	if err != nil {
		return err
	}
	type pair struct{ old, new scm.TreeEntry }
	entries := make(map[string]pair, max(len(oldEntries), len(newEntries)))
	for _, e := range oldEntries {
		entries[e.Name] = pair{old: e}
	}
	for _, e := range newEntries {
		entries[e.Name] = pair{old: entries[e.Name].old, new: e}
	}
	var names []string
	for name, p := range entries {
		// An identical Git object covers an entire subtree or blob. The
		// executable bit lives in the parent tree, outside the blob ID.
		if p.old.OID != "" && p.old.OID == p.new.OID && p.old.Mode == p.new.Mode {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		p := path.Join(dir, name)
		entry := entries[name]
		old, err := r.remoteFile(ctx, parent, p, entry.old.Entry())
		if err != nil {
			return err
		}
		new, err := r.remoteFile(ctx, commit, p, entry.new.Entry())
		if err != nil {
			return err
		}
		if gitChange(old, new) != ' ' {
			*deltas = append(*deltas, gitDelta{path: p, old: old, new: new})
		}
		if entry.old.Mode.IsDir() || entry.new.Mode.IsDir() {
			oldRef, newRef := parent, commit
			if !entry.old.Mode.IsDir() {
				oldRef = ""
			}
			if !entry.new.Mode.IsDir() {
				newRef = ""
			}
			if err := r.treeDeltas(ctx, oldRef, newRef, p, deltas); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *gitDiffAttributes) patch(ctx context.Context, out io.Writer, delta gitDelta, contextLines int) error {
	if delta.from == "" && gitChange(delta.old, delta.new) == ' ' {
		return nil
	}
	after, err := a.mode(ctx, delta.path)
	if err != nil {
		return err
	}
	before := after
	if delta.from != "" {
		before, err = a.mode(ctx, delta.from)
		if err != nil {
			return err
		}
	}
	return gitPatchDelta(ctx, out, delta, before, after, contextLines)
}

// printPatches prints the changes between two snapshots, given as deltas
// ordered by repository-relative path, with git's default rename detection.
func (r gitRepo) printPatches(ctx context.Context, out io.Writer, deltas []gitDelta) error {
	attrs := r.diffAttributes()
	return r.emitRenamed(ctx, deltas, gitDiffFilter{}, func(delta gitDelta) error {
		return attrs.patch(ctx, out, delta, 3)
	})
}

func (r gitRepo) emitRenamed(ctx context.Context, deltas []gitDelta, filter gitDiffFilter, emit func(gitDelta) error) error {
	deltas, err := r.renames(ctx, deltas)
	if err != nil {
		return err
	}
	if filter.all && !slices.ContainsFunc(deltas, filter.matches) {
		return ctx.Err()
	}
	for _, delta := range deltas {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !filter.all && !filter.matches(delta) {
			continue
		}
		if err := emit(delta); err != nil {
			return err
		}
	}
	return nil
}

// Git's default patch header uses seven hexadecimal digits of the blob ID.
// An absent side is all zeroes, distinct from a present but empty blob.
func (f gitFile) patchID() string {
	if !f.found {
		return "0000000"
	}
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(f.data))
	h.Write(f.data)
	return fmt.Sprintf("%x", h.Sum(nil)[:4])[:7]
}

func gitPatchIndex(out io.Writer, parents []gitFile, result gitFile) {
	// Opaque gitlinks do not expose their target commit as a blob.
	if result.mode.Type() == fs.ModeIrregular {
		return
	}
	ids := make([]string, len(parents))
	for i, parent := range parents {
		if parent.mode.Type() == fs.ModeIrregular {
			return
		}
		ids[i] = parent.patchID()
	}
	fmt.Fprintf(out, "index %s..%s", strings.Join(ids, ","), result.patchID())
	if len(parents) == 1 && parents[0].found && result.found && gitMode(parents[0].mode) == gitMode(result.mode) {
		fmt.Fprintf(out, " %s", gitMode(result.mode))
	}
	fmt.Fprintln(out)
}

func gitPatchLineLimit(name string) error {
	return fmt.Errorf("cannot show patch for %q: input exceeds %d lines. Use git diff --name-only for changed paths or git show <commit>:<path> for file contents", name, maxDiffLines)
}

func gitPatchDelta(ctx context.Context, out io.Writer, delta gitDelta, oldMode, newMode gitDiffMode, contextLines int) error {
	p, old, new := delta.path, delta.old, delta.new
	change := gitChange(old, new)
	if delta.from != "" {
		change = 'R'
	}
	if change == ' ' {
		return nil
	}
	if change == 'T' {
		// A type change prints two patches. Check the addition before
		// writing the deletion, which checks its own input below.
		if !newMode.binary(new.data) && tooManyDiffLines(new.data) {
			return gitPatchLineLimit(p)
		}
		if err := gitPatchDelta(ctx, out, gitDelta{path: p, old: old}, oldMode, newMode, contextLines); err != nil {
			return err
		}
		return gitPatchDelta(ctx, out, gitDelta{path: p, new: new}, oldMode, newMode, contextLines)
	}
	same := bytes.Equal(old.data, new.data)
	binary := old.found && oldMode.binary(old.data) || new.found && newMode.binary(new.data)
	if !same && !binary && (tooManyDiffLines(old.data) || tooManyDiffLines(new.data)) {
		return gitPatchLineLimit(p)
	}
	from := p
	if delta.from != "" {
		from = delta.from
	}
	a, b := gitQuotePath("a/"+from), gitQuotePath("b/"+p)
	var header strings.Builder
	fmt.Fprintf(&header, "diff --git %s %s\n", a, b)
	switch change {
	case 'A':
		fmt.Fprintf(&header, "new file mode %s\n", gitMode(new.mode))
		a = "/dev/null"
	case 'D':
		fmt.Fprintf(&header, "deleted file mode %s\n", gitMode(old.mode))
		b = "/dev/null"
	case 'M', 'R':
		if gitMode(old.mode) != gitMode(new.mode) {
			fmt.Fprintf(&header, "old mode %s\nnew mode %s\n", gitMode(old.mode), gitMode(new.mode))
		}
	}
	if change == 'R' {
		fmt.Fprintf(&header, "similarity index %d%%\nrename from %s\nrename to %s\n", delta.score*100/gitMaxScore, gitQuotePath(from), gitQuotePath(p))
	}
	if !same || old.found != new.found {
		gitPatchIndex(&header, []gitFile{old}, new)
	}
	if same {
		return writeText(out, header.String())
	}
	if binary {
		fmt.Fprintf(&header, "Binary files %s and %s differ\n", a, b)
		return writeText(out, header.String())
	}
	fmt.Fprintf(&header, "--- %s%s\n+++ %s%s\n", a, gitPathSeparator(a), b, gitPathSeparator(b))
	if err := writeText(out, header.String()); err != nil {
		return err
	}
	return printUnifiedDiff(ctx, out, old.data, new.data, contextLines, diffGit)
}

type gitEdit struct {
	oldStart, oldEnd int
	newStart, newEnd int
}

// diffEdits skips the common prefix and suffix and coalesces consecutive
// additions and deletions into a single change, in original line coordinates.
func diffEdits(ctx context.Context, before, after []string) ([]gitEdit, error) {
	prefix := 0
	for prefix < len(before) && prefix < len(after) && before[prefix] == after[prefix] {
		if prefix%4096 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		prefix++
	}
	if prefix == len(before) && prefix == len(after) {
		return nil, ctx.Err()
	}
	oldEnd, newEnd := len(before), len(after)
	for oldEnd > prefix && newEnd > prefix && before[oldEnd-1] == after[newEnd-1] {
		if oldEnd%4096 == 0 && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		oldEnd--
		newEnd--
	}
	edits := gitEdits(ctx, before[prefix:oldEnd], after[prefix:newEnd], prefix)
	grouped := edits[:0]
	for _, edit := range edits {
		if n := len(grouped); n > 0 && grouped[n-1].oldEnd == edit.oldStart && grouped[n-1].newEnd == edit.newStart {
			grouped[n-1].oldEnd, grouped[n-1].newEnd = edit.oldEnd, edit.newEnd
		} else {
			grouped = append(grouped, edit)
		}
	}
	return grouped, ctx.Err()
}

// gitEdits finds a shortest edit script using Myers' diagonal search.
// Bound the search for heavily rewritten files and emit one replacement in
// that case so patch size remains linear in the input size.
func gitEdits(ctx context.Context, before, after []string, offset int) []gitEdit {
	if len(before) == 0 || len(after) == 0 {
		return []gitEdit{{offset, offset + len(before), offset, offset + len(after)}}
	}
	const maxDistance = 256
	var trace [][]int
	for distance := 0; distance <= min(maxDistance, len(before)+len(after)); distance++ {
		if ctx.Err() != nil {
			return nil
		}
		row := make([]int, distance+1)
		for i := range row {
			diagonal := 2*i - distance
			x := 0
			if distance != 0 {
				previous := trace[distance-1]
				if gitInsertion(previous, i) {
					x = previous[i]
				} else {
					x = previous[i-1] + 1
				}
			}
			y := x - diagonal
			for x < len(before) && y < len(after) && before[x] == after[y] {
				if x%4096 == 0 && ctx.Err() != nil {
					return nil
				}
				x++
				y++
			}
			row[i] = x
			if x == len(before) && y == len(after) {
				return gitTraceEdits(trace, len(before), len(after), offset)
			}
		}
		trace = append(trace, row)
	}
	return []gitEdit{{offset, offset + len(before), offset, offset + len(after)}}
}

func gitInsertion(previous []int, i int) bool {
	return i == 0 || (i < len(previous) && previous[i-1] < previous[i])
}

func gitTraceEdits(trace [][]int, x, y, offset int) []gitEdit {
	edits := make([]gitEdit, len(trace))
	for distance := len(trace); distance > 0; distance-- {
		diagonal := x - y
		i := (diagonal + distance) / 2
		previous := trace[distance-1]
		if gitInsertion(previous, i) {
			x = previous[i]
			y = x - (diagonal + 1)
			edits[distance-1] = gitEdit{x + offset, x + offset, y + offset, y + offset + 1}
		} else {
			x = previous[i-1]
			y = x - (diagonal - 1)
			edits[distance-1] = gitEdit{x + offset, x + offset + 1, y + offset, y + offset}
		}
	}
	return edits
}

// Git's default function-name heuristic for ordinary and combined hunks.
func gitHunkHeading(text string) bool {
	if text == "" {
		return false
	}
	c := text[0]
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || c == '_' || c == '$'
}

type diffFormat uint8

const (
	diffUnified diffFormat = iota
	diffGit                // Include the nearest function heading.
	diffGo                 // gofmt always prints both counts and separates touching hunks.
)

// printUnifiedDiff prints the hunks only. Callers choose their file labels
// and binary detection before asking for a line comparison.
func printUnifiedDiff(ctx context.Context, out io.Writer, old, new []byte, contextLines int, format diffFormat) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	before, after := gitLines(old), gitLines(new)
	edits, err := diffEdits(ctx, before, after)
	if err != nil {
		return err
	}
	// Limit before doubling so even a very large -U count cannot overflow.
	mergeGap := 2 * min(contextLines, max(len(before), len(after)))
	if format == diffGo {
		mergeGap--
	}
	var heading string
	scanned := 0
	for len(edits) != 0 {
		end := 1
		for end < len(edits) && edits[end].oldStart-edits[end-1].oldEnd <= mergeGap {
			end++
		}
		first, last := edits[0], edits[end-1]
		leading := min(contextLines, first.oldStart, first.newStart)
		trailing := min(contextLines, len(before)-last.oldEnd, len(after)-last.newEnd)
		oldPos := first.oldStart - leading
		// xdiff finds the nearest heading before the hunk in the old file.
		// Retain it across hunks if no later heading supersedes it.
		if format == diffGit {
			for i := oldPos - 1; i >= scanned; i-- {
				if line := before[i]; gitHunkHeading(line) {
					heading = " " + strings.TrimRight(line[:min(len(line), 80)], " \t\n\v\f\r")
					break
				}
			}
			scanned = oldPos
		}
		oldRange := format.lineRange(oldPos, last.oldEnd+trailing)
		newRange := format.lineRange(first.newStart-leading, last.newEnd+trailing)
		if err := writeText(out, fmt.Sprintf("@@ -%s +%s @@%s\n", oldRange, newRange, heading)); err != nil {
			return err
		}
		for _, edit := range edits[:end] {
			if err := printDiffLines(ctx, out, " ", before[oldPos:edit.oldStart]); err != nil {
				return err
			}
			if err := printDiffLines(ctx, out, "-", before[edit.oldStart:edit.oldEnd]); err != nil {
				return err
			}
			if err := printDiffLines(ctx, out, "+", after[edit.newStart:edit.newEnd]); err != nil {
				return err
			}
			oldPos = edit.oldEnd
		}
		if err := printDiffLines(ctx, out, " ", before[oldPos:last.oldEnd+trailing]); err != nil {
			return err
		}
		edits = edits[end:]
	}
	return nil
}

func gitPathSeparator(quotedPath string) string {
	if !strings.HasPrefix(quotedPath, `"`) && strings.ContainsRune(quotedPath, ' ') {
		return "\t"
	}
	return ""
}

func gitQuotePath(name string) string {
	var quoted strings.Builder
	for i := 0; i < len(name); i++ {
		switch c := name[i]; c {
		case '\a':
			quoted.WriteString(`\a`)
		case '\b':
			quoted.WriteString(`\b`)
		case '\t':
			quoted.WriteString(`\t`)
		case '\n':
			quoted.WriteString(`\n`)
		case '\v':
			quoted.WriteString(`\v`)
		case '\f':
			quoted.WriteString(`\f`)
		case '\r':
			quoted.WriteString(`\r`)
		case '\\', '"':
			quoted.WriteByte('\\')
			quoted.WriteByte(c)
		default:
			if c < ' ' || c >= 127 {
				fmt.Fprintf(&quoted, `\%03o`, c)
			} else {
				quoted.WriteByte(c)
			}
		}
	}
	if quoted.Len() != len(name) {
		return `"` + quoted.String() + `"`
	}
	return name
}

func gitMode(mode fs.FileMode) string {
	switch {
	case mode.Type() == fs.ModeIrregular:
		return "160000"
	case mode&fs.ModeSymlink != 0:
		return "120000"
	case mode.Perm()&0111 != 0:
		return "100755"
	default:
		return "100644"
	}
}

func gitLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	lines := strings.SplitAfter(string(data), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func (format diffFormat) lineRange(start, end int) string {
	switch end - start {
	case 0:
		return fmt.Sprintf("%d,0", start)
	case 1:
		if format != diffGo {
			return fmt.Sprint(start + 1)
		}
	}
	return fmt.Sprintf("%d,%d", start+1, end-start)
}

func printDiffLines(ctx context.Context, out io.Writer, prefix string, lines []string) error {
	if len(lines) == 0 {
		return ctx.Err()
	}
	// Reuse one buffer for short lines. Split very long lines so a reader
	// can stop the pipeline before the entire line is copied or written.
	const chunkSize = 32 << 10
	chunk := make([]byte, 0, min(chunkSize, len(prefix)+len(lines[0])))
	for _, line := range lines {
		chunk = append(chunk[:0], prefix...)
		for rest := line; len(rest) > 0; {
			if err := ctx.Err(); err != nil {
				return err
			}
			n := min(chunkSize-len(chunk), len(rest))
			chunk = append(chunk, rest[:n]...)
			rest = rest[n:]
			written, err := out.Write(chunk)
			if err != nil {
				return err
			}
			if written != len(chunk) {
				return io.ErrShortWrite
			}
			chunk = chunk[:0]
		}
		if !strings.HasSuffix(line, "\n") {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := writeText(out, "\n\\ No newline at end of file\n"); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}
