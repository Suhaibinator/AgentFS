package shell

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

func gitCommands() map[string]Command { return map[string]Command{"git": runGit} }

var gitSubcommands = []string{"status", "diff", "log", "show", "branch", "checkout", "add", "commit", "push"}

const (
	gitAddUsage = "Use git add <path> or git add -A"
	gitLogUsage = "Use git log --oneline -n 5 or git log -n 5"
)

type gitRepo struct {
	call     *Call
	root     string
	mount    vfs.Mount
	provider scm.Provider
}

func runGit(ctx context.Context, call *Call) error {
	if len(call.Args) == 0 {
		return fmt.Errorf("git requires a subcommand. Try git status --short")
	}
	subcommand := call.Args[0]
	if strings.HasPrefix(subcommand, "-") {
		return fmt.Errorf("unsupported git global option %q. Try git status --short from inside a Git mount", subcommand)
	}
	if !slices.Contains(gitSubcommands, subcommand) {
		return fmt.Errorf("unsupported git subcommand %q. Available commands are %s. Try git status --short", subcommand, strings.Join(gitSubcommands, ", "))
	}
	root, mount, ok := call.FS.MountFor(call.FS.Abs("."))
	if !ok {
		return fmt.Errorf("not inside a Git mount")
	}
	r := gitRepo{call, root, mount, call.FS.Provider(mount.Provider)}
	if r.provider == nil {
		return fmt.Errorf("Git provider %q unavailable", mount.Provider)
	}
	args := call.Args[1:]
	switch subcommand {
	case "status":
		if len(args) > 1 || (len(args) == 1 && args[0] != "--short" && args[0] != "-s" && args[0] != "--porcelain") {
			return gitArgumentError(subcommand, args, "git status or git status --short")
		}
		format := "long"
		if len(args) == 1 {
			format = strings.TrimLeft(args[0], "-")
		}
		return r.status(ctx, format)
	case "diff":
		if len(args) > 1 || (len(args) == 1 && args[0] != "--cached" && args[0] != "--staged") {
			return gitArgumentError(subcommand, args, "git diff or git diff --cached")
		}
		return r.diff(ctx, len(args) > 0)
	case "log":
		return r.log(ctx, args)
	case "show":
		return r.show(ctx, args)
	case "branch":
		if len(args) != 0 && !(len(args) == 1 && args[0] == "--list") {
			return gitArgumentError(subcommand, args, "git branch --list")
		}
		return r.branch(ctx)
	case "checkout":
		if len(args) != 1 || strings.HasPrefix(args[0], "-") {
			return gitArgumentError(subcommand, args, "git checkout branch")
		}
		return r.checkout(ctx, args[0])
	case "add":
		return r.add(ctx, args)
	case "commit":
		if len(args) != 2 || args[0] != "-m" {
			return gitArgumentError(subcommand, args, "git commit -m message")
		}
		message := gitCleanMessage(args[1])
		if message == "" {
			return fmt.Errorf("Aborting commit due to empty commit message. Use git commit -m message")
		}
		return r.commit(ctx, message)
	case "push":
		if len(args) != 0 {
			return gitArgumentError(subcommand, args, "git push")
		}
		return r.push(ctx)
	}
	return fmt.Errorf("unsupported git subcommand %q", subcommand)
}

func gitArgumentError(subcommand string, args []string, alternative string) error {
	if len(args) == 0 {
		return fmt.Errorf("missing git %s arguments. Use %s", subcommand, alternative)
	}
	return fmt.Errorf("unsupported git %s arguments %q. Use %s", subcommand, args, alternative)
}

func gitWithin(p, scope string) bool {
	return p == scope || strings.HasPrefix(p, strings.TrimSuffix(scope, "/")+"/")
}

func (r gitRepo) relative(p string) string {
	return strings.TrimPrefix(strings.TrimPrefix(p, r.root), "/")
}

func (r gitRepo) owns(p string) bool {
	root, _, ok := r.call.FS.MountFor(p)
	return ok && root == r.root
}

func (r gitRepo) index() map[string]vfs.Node {
	index := make(map[string]vfs.Node)
	for p, node := range r.call.FS.State.Index {
		if r.owns(p) {
			index[p] = node
		}
	}
	return index
}

func gitPaths(nodes map[string]vfs.Node) []string {
	paths := make([]string, 0, len(nodes))
	for p := range nodes {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	return paths
}

// Recursive removal records one overlay tombstone per tracked file.
func (r gitRepo) candidates(scopes ...string) map[string]vfs.Node {
	paths := r.index()
	for p := range r.call.FS.State.Overlay {
		if p != r.root && r.owns(p) {
			paths[p] = vfs.Node{}
		}
	}
	for p := range paths {
		selected := false
		for _, scope := range scopes {
			if gitWithin(p, scope) {
				selected = true
				break
			}
		}
		if !selected {
			delete(paths, p)
		}
	}
	return paths
}

type gitFile struct {
	data  []byte
	mode  fs.FileMode
	found bool
}

func (r gitRepo) base(ctx context.Context, p string) (gitFile, error) {
	entry, err := r.call.FS.BaseStat(ctx, p)
	if errors.Is(err, fs.ErrNotExist) {
		return gitFile{}, nil
	}
	if err != nil {
		return gitFile{}, err
	}
	if entry.Mode.IsDir() {
		return gitFile{}, nil
	}
	if entry.Mode.Type() == fs.ModeIrregular {
		return gitFile{mode: entry.Mode, found: true}, nil
	}
	data, err := r.call.FS.BaseBlob(ctx, p)
	return gitFile{data, entry.Mode, true}, err
}

func (r gitRepo) work(ctx context.Context, p string) (gitFile, error) {
	entry, err := r.call.FS.Stat(ctx, p)
	if errors.Is(err, fs.ErrNotExist) {
		return gitFile{}, nil
	}
	if err != nil {
		return gitFile{}, err
	}
	if entry.Mode.IsDir() {
		return gitFile{}, nil
	}
	if entry.Mode.Type() == fs.ModeIrregular {
		return gitFile{mode: entry.Mode, found: true}, nil
	}
	data, err := r.call.FS.ReadBlob(ctx, p)
	return gitFile{data, entry.Mode, true}, err
}

func (r gitRepo) nodeFile(node vfs.Node) (gitFile, error) {
	if node.Kind != vfs.File {
		return gitFile{}, nil
	}
	data, ok := r.call.FS.State.Blobs[node.Ref]
	if !ok {
		return gitFile{}, fmt.Errorf("missing Git blob %q", node.Ref)
	}
	return gitFile{data, node.Mode, true}, nil
}

func gitChange(old, new gitFile) byte {
	switch {
	case old.found && !new.found:
		return 'D'
	case !old.found && new.found:
		return 'A'
	case old.found && old.mode.Type() != new.mode.Type():
		return 'T'
	case old.found && (gitMode(old.mode) != gitMode(new.mode) || !bytes.Equal(old.data, new.data)):
		return 'M'
	default:
		return ' '
	}
}

func (r gitRepo) files(ctx context.Context, p string) (base, index, work gitFile, err error) {
	base, err = r.base(ctx, p)
	if err != nil {
		return
	}
	index = base
	if node, ok := r.call.FS.State.Index[p]; ok {
		index, err = r.nodeFile(node)
		if err != nil {
			return
		}
	}
	work, err = r.work(ctx, p)
	return
}

// gitRelative names an absolute repository path relative to the current
// directory, as git status does outside porcelain output.
func gitRelative(cwd, p string) string {
	from := strings.Split(strings.Trim(cwd, "/"), "/")
	to := strings.Split(strings.Trim(p, "/"), "/")
	if cwd == "/" {
		from = nil
	}
	common := 0
	for common < len(from) && common < len(to)-1 && from[common] == to[common] {
		common++
	}
	parts := make([]string, 0, len(from)-common+len(to)-common)
	for range from[common:] {
		parts = append(parts, "..")
	}
	return strings.Join(append(parts, to[common:]...), "/")
}

type gitStatusEntry struct {
	x, y byte
	path string
	from string // the source of a staged rename
}

var gitStatusLabels = map[byte]string{'A': "new file:", 'D': "deleted:", 'M': "modified:", 'R': "renamed:", 'T': "typechange:"}

// status prints the long format, the cwd-relative short format, or the
// repository-relative porcelain v1 format, with git's defaults: staged
// renames are detected, ignored files are left out, and an untracked
// directory is listed once rather than file by file.
func (r gitRepo) status(ctx context.Context, format string) error {
	paths := r.candidates(r.root)
	ignores := r.ignores()
	var changes []gitStatusEntry
	var staged []gitDelta
	var untrackedFiles []string
	for _, p := range gitPaths(paths) {
		base, index, work, err := r.files(ctx, p)
		if err != nil {
			return err
		}
		x, y := gitChange(base, index), gitChange(index, work)
		if y == 'A' {
			ignored, err := ignores.ignored(ctx, p)
			if err != nil {
				return err
			}
			if !ignored {
				untrackedFiles = append(untrackedFiles, p)
			}
			y = ' '
		}
		if x != ' ' || y != ' ' {
			changes = append(changes, gitStatusEntry{x: x, y: y, path: p})
			staged = append(staged, gitDelta{path: p, old: base, new: index})
		}
	}
	// A staged rename replaces its source's deletion; git lists it by its
	// destination, whose worktree state fills the second column.
	renamed, err := r.renames(ctx, staged)
	if err != nil {
		return err
	}
	sources := make(map[string]string)
	for _, delta := range renamed {
		if delta.from != "" {
			sources[delta.path] = delta.from
		}
	}
	renamedFrom := make(map[string]bool)
	for i, change := range changes {
		if from, ok := sources[change.path]; ok {
			changes[i].x, changes[i].from = 'R', from
			renamedFrom[from] = true
		}
	}
	changes = slices.DeleteFunc(changes, func(change gitStatusEntry) bool {
		return renamedFrom[change.path] && change.x == 'D' && change.y == ' '
	})
	untracked, err := r.untrackedEntries(ctx, untrackedFiles)
	if err != nil {
		return err
	}
	cwd := r.call.FS.Abs(".")
	name := func(p string, quoteSpace bool) string {
		directory := strings.HasSuffix(p, "/")
		p = strings.TrimSuffix(p, "/")
		relative := r.relative(p)
		if format != "porcelain" {
			relative = gitRelative(cwd, p)
		}
		if directory {
			relative += "/"
			if relative == "/" {
				relative = "./"
			}
		}
		quoted := gitQuotePath(relative)
		if quoteSpace && quoted == relative && strings.ContainsRune(relative, ' ') {
			quoted = `"` + relative + `"`
		}
		return quoted
	}
	changeName := func(change gitStatusEntry, quoteSpace bool) string {
		if change.from == "" {
			return name(change.path, quoteSpace)
		}
		return name(change.from, quoteSpace) + " -> " + name(change.path, quoteSpace)
	}
	out := r.call.Stdout
	if format != "long" {
		for _, change := range changes {
			if _, err := fmt.Fprintf(out, "%c%c %s\n", change.x, change.y, changeName(change, true)); err != nil {
				return err
			}
		}
		for _, p := range untracked {
			if _, err := fmt.Fprintf(out, "?? %s\n", name(p, true)); err != nil {
				return err
			}
		}
		return nil
	}
	var text strings.Builder
	if r.mount.Branch == "" {
		fmt.Fprintf(&text, "HEAD detached at %s\n", r.mount.Commit)
	} else {
		// The mount's published branch is the upstream; status does not fetch.
		fmt.Fprintf(&text, "On branch %s\n", r.mount.Branch)
		upstream := "origin/" + r.mount.Branch
		switch ahead := len(r.call.FS.State.Pending[r.root]); ahead {
		case 0:
			fmt.Fprintf(&text, "Your branch is up to date with '%s'.\n\n", upstream)
		default:
			plural := "s"
			if ahead == 1 {
				plural = ""
			}
			fmt.Fprintf(&text, "Your branch is ahead of '%s' by %d commit%s.\n  (use \"git push\" to publish your local commits)\n\n", upstream, ahead, plural)
		}
	}
	var stagedChanges, unstaged []gitStatusEntry
	deleted := false
	for _, change := range changes {
		if change.x != ' ' {
			stagedChanges = append(stagedChanges, change)
		}
		if change.y != ' ' {
			unstaged = append(unstaged, change)
			deleted = deleted || change.y == 'D'
		}
	}
	section := func(title string, hints []string, lines []string) {
		if len(lines) == 0 {
			return
		}
		text.WriteString(title)
		text.WriteString(":\n")
		for _, hint := range hints {
			fmt.Fprintf(&text, "  (use \"%s)\n", hint)
		}
		for _, line := range lines {
			fmt.Fprintf(&text, "\t%s\n", line)
		}
		text.WriteString("\n")
	}
	describe := func(entries []gitStatusEntry, staged bool) []string {
		lines := make([]string, 0, len(entries))
		for _, entry := range entries {
			code, label := entry.y, name(entry.path, false)
			if staged {
				code, label = entry.x, changeName(entry, false)
			}
			lines = append(lines, fmt.Sprintf("%-12s%s", gitStatusLabels[code], label))
		}
		return lines
	}
	section("Changes to be committed", []string{`git restore --staged <file>..." to unstage`}, describe(stagedChanges, true))
	add := "git add"
	if deleted {
		add = "git add/rm"
	}
	section("Changes not staged for commit", []string{add + ` <file>..." to update what will be committed`, `git restore <file>..." to discard changes in working directory`}, describe(unstaged, false))
	untrackedLines := make([]string, 0, len(untracked))
	for _, p := range untracked {
		untrackedLines = append(untrackedLines, name(p, false))
	}
	section("Untracked files", []string{`git add <file>..." to include in what will be committed`}, untrackedLines)
	switch {
	case len(stagedChanges) != 0:
	case len(unstaged) != 0:
		text.WriteString("no changes added to commit (use \"git add\" and/or \"git commit -a\")\n")
	case len(untracked) != 0:
		text.WriteString("nothing added to commit but untracked files present (use \"git add\" to track)\n")
	default:
		text.WriteString("nothing to commit, working tree clean\n")
	}
	_, err = io.WriteString(out, text.String())
	return err
}

// untrackedEntries lists untracked files as git status does by default
// (status.showUntrackedFiles=normal): a file inside a directory that holds
// no tracked files is shown as its outermost such directory, with a slash.
// The result is sorted, a directory name sorting with its slash.
func (r gitRepo) untrackedEntries(ctx context.Context, files []string) ([]string, error) {
	tracked := &gitTracked{r: r, cache: make(map[string]bool)}
	seen := make(map[string]bool)
	var entries []string
	for _, p := range files {
		entry := p
		for dir := r.root; ; {
			rest := strings.TrimPrefix(p, dir+"/")
			first, _, nested := strings.Cut(rest, "/")
			if !nested {
				break
			}
			dir = dir + "/" + first
			inside, err := tracked.under(ctx, dir)
			if err != nil {
				return nil, err
			}
			if !inside {
				entry = dir + "/"
				break
			}
		}
		if seen[entry] {
			continue
		}
		seen[entry] = true
		// A directory that replaces a file still in the index is not listed:
		// git matches the entry against the index without its slash.
		if strings.HasSuffix(entry, "/") {
			if _, index, _, err := r.files(ctx, strings.TrimSuffix(entry, "/")); err != nil {
				return nil, err
			} else if index.found {
				continue
			}
		}
		entries = append(entries, entry)
	}
	sort.Strings(entries)
	return entries, nil
}

func (r gitRepo) add(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("missing git add path. %s", gitAddUsage)
	}
	scopes := make([]string, 0, len(args))
	var globs []gitAddGlob
	directoryOnly := make(map[string]bool)
	literal, all := false, false
	for _, arg := range args {
		if !literal && arg == "--" {
			literal = true
			continue
		}
		if !literal && (arg == "-A" || arg == "--all") {
			all = true
			continue
		}
		if arg == "" {
			return fmt.Errorf("empty Git pathspec. %s", gitAddUsage)
		}
		if !literal && strings.HasPrefix(arg, "-") {
			return fmt.Errorf("unsupported git add option %q. %s", arg, gitAddUsage)
		}
		if strings.HasPrefix(arg, ":") {
			return fmt.Errorf("unsupported git add pathspec %q. %s (prefix a literal relative path with ./)", arg, gitAddUsage)
		}
		p := r.call.FS.Abs(arg)
		if !r.owns(p) {
			return fmt.Errorf("path outside Git mount: %s", arg)
		}
		needsDirectory := strings.HasSuffix(arg, "/") || strings.HasSuffix(arg, "/.")
		glob, err := r.addGlob(arg, p, needsDirectory)
		if err != nil {
			return err
		}
		if glob != nil {
			globs = append(globs, *glob)
			continue
		}
		if previous, ok := directoryOnly[p]; ok {
			directoryOnly[p] = previous || needsDirectory
			continue
		}
		directoryOnly[p] = needsDirectory
		scopes = append(scopes, p)
	}
	if len(scopes) == 0 && len(globs) == 0 {
		if !all {
			return fmt.Errorf("missing git add path. %s", gitAddUsage)
		}
		scopes = append(scopes, r.root)
	}
	paths := r.candidates(scopes...)
	state := r.call.FS.State
	for _, scope := range scopes {
		entry, err := r.call.FS.Stat(ctx, scope)
		if err == nil {
			if directoryOnly[scope] && !entry.Mode.IsDir() {
				return fmt.Errorf("pathspec did not match: %s/", scope)
			}
			// A selected child can replace an ancestor file only if the child
			// exists in the working tree. A missing child stages removal alone.
			r.addAncestors(paths, scope)
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		matched := false
		for _, p := range gitPaths(paths) {
			if !gitWithin(p, scope) || (p == scope && directoryOnly[scope]) {
				continue
			}
			if node, ok := state.Index[p]; ok {
				if node.Kind == vfs.File {
					matched = true
					break
				}
				continue
			}
			base, err := r.call.FS.BaseStat(ctx, p)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			if err == nil && !base.Mode.IsDir() {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("pathspec did not match: %s", scope)
		}
	}
	// Untracked files that .gitignore excludes are not added. A pathspec
	// that names an ignored path, or a path inside an ignored directory,
	// is reported after the other paths are staged.
	ignores := r.ignores()
	for _, glob := range globs {
		if err := r.addGlobPaths(ctx, glob, paths, ignores); err != nil {
			return err
		}
	}
	reported := make(map[string]bool)
	for _, scope := range scopes {
		entry, err := r.call.FS.Stat(ctx, scope)
		excluded, err := ignores.excludedAt(ctx, scope, err == nil && entry.Mode.IsDir())
		if err != nil {
			return err
		}
		if excluded == "" {
			continue
		}
		if _, index, _, err := r.files(ctx, excluded); err != nil {
			return err
		} else if !index.found {
			reported[r.relative(excluded)] = true
		}
	}
	staged := make(map[string]vfs.Node)
	blobs := make(map[string][]byte)
	for _, p := range gitPaths(paths) {
		base, index, work, err := r.files(ctx, p)
		if err != nil {
			return err
		}
		if !index.found && work.found {
			ignored, err := ignores.ignored(ctx, p)
			if err != nil {
				return err
			}
			if ignored {
				continue
			}
		}
		switch gitChange(base, work) {
		case ' ':
			staged[p] = vfs.Node{}
		case 'D':
			staged[p] = vfs.Node{Kind: vfs.Delete}
		default:
			id := fmt.Sprintf("sha256:%x", sha256.Sum256(work.data))
			staged[p] = vfs.Node{Kind: vfs.File, Ref: id, Mode: work.mode}
			blobs[id] = work.data
		}
	}
	if state.Index == nil {
		state.Index = make(map[string]vfs.Node)
	}
	if state.Blobs == nil {
		state.Blobs = make(map[string][]byte)
	}
	for p, node := range staged {
		if node.Kind == "" {
			delete(state.Index, p)
		} else {
			state.Index[p] = node
		}
	}
	maps.Copy(state.Blobs, blobs)
	if len(reported) == 0 {
		return nil
	}
	var message strings.Builder
	message.WriteString("The following paths are ignored by one of your .gitignore files:\n")
	for _, name := range slices.Sorted(maps.Keys(reported)) {
		message.WriteString(gitQuotePath(name))
		message.WriteString("\n")
	}
	message.WriteString("hint: The other paths were added. git add -f is unsupported; change the .gitignore rules to add an ignored path.")
	return errors.New(message.String())
}

func (r gitRepo) commit(ctx context.Context, message string) error {
	index := r.index()
	if len(index) == 0 {
		return fmt.Errorf("nothing staged to commit")
	}
	state := r.call.FS.State
	parent := r.mount.Commit
	if pending := state.Pending[r.root]; len(pending) != 0 {
		parent = pending[len(pending)-1].ID
	}
	created, ok := scm.CommitTime(ctx)
	if !ok {
		created = time.Now()
	}
	created = created.UTC()
	encoded, err := json.Marshal([]any{parent, message, index, created})
	if err != nil {
		return err
	}
	id := fmt.Sprintf("%x", sha256.Sum256(encoded))
	if state.Pending == nil {
		state.Pending = make(map[string][]vfs.LocalCommit)
	}
	state.Pending[r.root] = append(state.Pending[r.root], vfs.LocalCommit{ID: id, Message: message, Changes: index, CreatedAt: created})
	for p, node := range index {
		delete(state.Index, p)
		if state.Overlay[p] == node {
			delete(state.Overlay, p)
		}
	}
	fmt.Fprintf(r.call.Stdout, "[%s %.12s] %s\n", r.mount.Branch, id, gitSubject(message))
	return nil
}

func (r gitRepo) push(ctx context.Context) error {
	if r.mount.Branch == "" {
		return fmt.Errorf("cannot push a detached HEAD")
	}
	state := r.call.FS.State
	if len(state.Pending[r.root]) == 0 {
		fmt.Fprintln(r.call.Stdout, "Everything up-to-date")
		return nil
	}
	for len(state.Pending[r.root]) > 0 {
		pending := state.Pending[r.root]
		commit := pending[0]
		var changes []scm.Change
		for _, p := range gitPaths(commit.Changes) {
			node := commit.Changes[p]
			content, err := r.nodeFile(node)
			if err != nil {
				return err
			}
			changes = append(changes, scm.Change{Path: r.relative(p), Delete: node.Kind == vfs.Delete, Data: content.data, Mode: node.Mode})
		}
		created := commit.CreatedAt
		if created.IsZero() {
			created = time.Unix(0, 0).UTC()
		}
		next, err := r.provider.Publish(scm.WithCommitTime(ctx, created), r.mount.Repository, r.mount.Branch, r.mount.Commit, changes, commit.Message)
		if err != nil {
			return err
		}
		r.mount.Commit = next
		state.Mounts[r.root] = r.mount
		state.Pending[r.root] = pending[1:]
		if len(pending) == 1 {
			delete(state.Pending, r.root)
		}
		fmt.Fprintf(r.call.Stdout, "Pushed %s to %s\n", next, r.mount.Branch)
	}
	return nil
}

func (r gitRepo) branch(ctx context.Context) error {
	branches, err := r.provider.Branches(ctx, r.mount.Repository)
	if err != nil {
		return err
	}
	sort.Strings(branches)
	if r.mount.Branch == "" {
		fmt.Fprintf(r.call.Stdout, "* (HEAD detached at %s)\n", r.mount.Commit)
	}
	for _, branch := range branches {
		marker := " "
		if branch == r.mount.Branch {
			marker = "*"
		}
		fmt.Fprintf(r.call.Stdout, "%s %s\n", marker, branch)
	}
	return nil
}

func (r gitRepo) checkout(ctx context.Context, branch string) error {
	if branch == r.mount.Branch {
		fmt.Fprintf(r.call.Stdout, "Already on %q\n", branch)
		return nil
	}
	if len(r.call.FS.State.Pending[r.root]) != 0 || len(r.index()) != 0 {
		return fmt.Errorf("checkout requires an empty index and no unpublished commits")
	}
	if p, err := r.firstLocalChange(ctx); err != nil {
		return err
	} else if p != "" {
		return fmt.Errorf("checkout would overwrite local changes: %s", r.relative(p))
	}
	branches, err := r.provider.Branches(ctx, r.mount.Repository)
	if err != nil {
		return err
	}
	for _, name := range branches {
		if name == branch {
			commit, err := r.provider.Resolve(ctx, r.mount.Repository, branch)
			if err != nil {
				return err
			}
			if err := r.pin(ctx, commit, branch); err != nil {
				return err
			}
			fmt.Fprintf(r.call.Stdout, "Switched to branch %q\n", branch)
			return nil
		}
	}
	return fmt.Errorf("unknown branch %q. Use git branch --list to find an existing branch", branch)
}

// firstLocalChange returns the first path of the mount that differs between
// the pinned commit, the index and the work tree, or "" when it is clean.
func (r gitRepo) firstLocalChange(ctx context.Context) (string, error) {
	for _, p := range gitPaths(r.candidates(r.root)) {
		base, index, work, err := r.files(ctx, p)
		if err != nil {
			return "", err
		}
		if gitChange(base, index) != ' ' || gitChange(index, work) != ' ' {
			return p, nil
		}
	}
	return "", nil
}

// pin points the mount at commit on branch and drops its local overlay. The
// current directory must exist at commit.
func (r gitRepo) pin(ctx context.Context, commit, branch string) error {
	state := r.call.FS.State
	if state.Cwd != r.root {
		if _, err := r.provider.ReadDir(ctx, r.mount.Repository, commit, r.relative(state.Cwd)); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("branch %q does not contain the current directory %s", branch, state.Cwd)
			}
			return err
		}
	}
	r.mount.Commit, r.mount.Branch = commit, branch
	state.Mounts[r.root] = r.mount
	for p := range state.Overlay {
		if r.owns(p) {
			delete(state.Overlay, p)
		}
	}
	for p := range state.Modified {
		if r.owns(p) {
			delete(state.Modified, p)
		}
	}
	return nil
}

// fastForward moves a clean mount on its branch to the branch's remote tip,
// as git merge --ff-only with the remote branch does after a fetch.
func (r gitRepo) fastForward(ctx context.Context) error {
	if r.mount.Branch == "" {
		return errors.New("the mount is not on a branch")
	}
	tip, err := r.provider.Resolve(ctx, r.mount.Repository, r.mount.Branch)
	if err != nil {
		return err
	}
	if tip == r.mount.Commit {
		fmt.Fprintln(r.call.Stdout, "Already up to date.")
		return nil
	}
	if n := len(r.call.FS.State.Pending[r.root]); n != 0 {
		return fmt.Errorf("branch %q has %d unpushed local commit(s) and the remote branch has moved; not possible to fast-forward", r.mount.Branch, n)
	}
	if len(r.index()) != 0 {
		return errors.New("cannot fast-forward with staged changes; commit or unstage them first")
	}
	if p, err := r.firstLocalChange(ctx); err != nil {
		return err
	} else if p != "" {
		return fmt.Errorf("cannot fast-forward: local changes would be overwritten: %s", r.relative(p))
	}
	old := r.mount.Commit
	if err := r.pin(ctx, tip, r.mount.Branch); err != nil {
		return err
	}
	fmt.Fprintf(r.call.Stdout, "Updating %s..%s\nFast-forward\n", shortCommit(old), shortCommit(tip))
	return nil
}

func shortCommit(commit string) string {
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}

// gitCleanMessage applies git's default cleanup of a message given with -m:
// trailing whitespace is removed from each line, runs of empty lines become
// one, leading and trailing empty lines are dropped, and the message ends
// with a newline. A message with no text becomes empty.
func gitCleanMessage(message string) string {
	var out strings.Builder
	empties := 0
	for line := range strings.SplitSeq(message, "\n") {
		line = strings.TrimRight(line, " \t\n\v\f\r")
		if line == "" {
			empties++
			continue
		}
		if empties > 0 && out.Len() > 0 {
			out.WriteByte('\n')
		}
		empties = 0
		out.WriteString(line)
		out.WriteString("\n")
	}
	return out.String()
}

func gitSubject(message string) string {
	var subject []string
	for line := range strings.SplitSeq(message, "\n") {
		line = strings.TrimRight(line, " \t\r")
		if line == "" {
			if len(subject) == 0 {
				continue
			}
			break
		}
		subject = append(subject, line)
	}
	return strings.Join(subject, " ")
}

// printCommit prints a commit in git's medium format, or as one line.
func (r gitRepo) printCommit(id, message string, author scm.Signature, oneLine bool) error {
	if oneLine {
		_, err := fmt.Fprintf(r.call.Stdout, "%.12s %s\n", id, gitSubject(message))
		return err
	}
	identity := "(unknown)"
	if author.Name != "" || author.Email != "" {
		identity = author.Name + " <" + author.Email + ">"
	}
	date := "(unknown)"
	if !author.When.IsZero() {
		date = author.When.Format("Mon Jan 2 15:04:05 2006 -0700")
	}
	var text strings.Builder
	fmt.Fprintf(&text, "commit %s\nAuthor: %s\nDate:   %s\n\n", id, identity, date)
	for line := range strings.SplitSeq(strings.TrimSuffix(message, "\n"), "\n") {
		fmt.Fprintf(&text, "    %s\n", line)
	}
	_, err := io.WriteString(r.call.Stdout, text.String())
	return err
}

// localAuthor is the author of a pending commit: the identity the provider
// will record when it publishes the commit, dated when it was committed.
func (r gitRepo) localAuthor(commit vfs.LocalCommit) scm.Signature {
	var author scm.Signature
	if authors, ok := r.provider.(scm.AuthorProvider); ok {
		if name, email, ok := authors.PublishAuthor(r.mount.Repository); ok {
			author.Name, author.Email = name, email
		}
	}
	author.When = commit.CreatedAt
	if author.When.IsZero() {
		author.When = time.Unix(0, 0).UTC()
	}
	return author
}

// gitLogPage is the first history request of an unlimited git log. Later
// requests double it, so remote providers are asked only for what is printed.
const gitLogPage = 64

func (r gitRepo) log(ctx context.Context, args []string) error {
	limit, oneLine := -1, false
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		switch {
		case arg == "--oneline":
			oneLine = true
			continue
		case (arg == "-n" || arg == "--max-count") && len(args) > 0:
			arg, args = args[0], args[1:]
		case strings.HasPrefix(arg, "--max-count="):
			arg = strings.TrimPrefix(arg, "--max-count=")
		case len(arg) > 2 && strings.HasPrefix(arg, "-n"):
			arg = arg[2:]
		case len(arg) > 1 && arg[0] == '-' && arg[1] >= '0' && arg[1] <= '9':
			arg = arg[1:]
		default:
			return fmt.Errorf("unsupported git log argument %q. %s", arg, gitLogUsage)
		}
		var err error
		limit, err = strconv.Atoi(arg)
		if err != nil || limit < 0 {
			return fmt.Errorf("invalid git log count %q. %s", arg, gitLogUsage)
		}
	}
	// A blank line separates commits in the medium format.
	shown := false
	print := func(id, message string, author scm.Signature) error {
		if shown && !oneLine {
			if err := writeText(r.call.Stdout, "\n"); err != nil {
				return err
			}
		}
		shown = true
		return r.printCommit(id, message, author, oneLine)
	}
	pending := r.call.FS.State.Pending[r.root]
	for i := len(pending) - 1; i >= 0 && limit != 0; i-- {
		if err := print(pending[i].ID, pending[i].Message, r.localAuthor(pending[i])); err != nil {
			return err
		}
		limit--
	}
	if limit == 0 {
		return nil
	}
	// Without a count, git log prints the whole history. A provider returns
	// history in a stable order, so each larger request extends the last.
	printed := 0
	for request := gitLogPage; ; request *= 2 {
		if limit >= 0 {
			request = limit
		}
		commits, err := r.provider.Log(ctx, r.mount.Repository, r.mount.Commit, request)
		if err != nil {
			return err
		}
		for _, commit := range commits[min(printed, len(commits)):min(request, len(commits))] {
			if err := print(commit.ID, commit.Message, commit.Author); err != nil {
				return err
			}
			printed++
		}
		if limit >= 0 || len(commits) < request {
			return nil
		}
	}
}
