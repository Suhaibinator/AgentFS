package shell

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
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
		return r.status(ctx, len(args) > 0)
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
		if len(args) != 2 || args[0] != "-m" || strings.TrimSpace(args[1]) == "" {
			return gitArgumentError(subcommand, args, "git commit -m message")
		}
		return r.commit(ctx, args[1])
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

func (r gitRepo) status(ctx context.Context, short bool) error {
	paths := r.candidates(r.root)
	if !short {
		if r.mount.Branch == "" {
			fmt.Fprintf(r.call.Stdout, "HEAD detached at %s\n", r.mount.Commit)
		} else {
			fmt.Fprintf(r.call.Stdout, "On branch %s\n", r.mount.Branch)
		}
		if count := len(r.call.FS.State.Pending[r.root]); count != 0 {
			fmt.Fprintf(r.call.Stdout, "Your branch has %d unpublished commit(s).\n", count)
		}
	}
	dirty := false
	var untracked []string
	for _, p := range gitPaths(paths) {
		base, index, work, err := r.files(ctx, p)
		if err != nil {
			return err
		}
		x, y := gitChange(base, index), gitChange(index, work)
		if x == ' ' && y == ' ' {
			continue
		}
		relative := r.relative(p)
		name := gitQuotePath(relative)
		if name == relative && strings.ContainsRune(name, ' ') {
			name = `"` + name + `"`
		}
		if y == 'A' {
			untracked = append(untracked, name)
			y = ' '
		}
		if x != ' ' || y != ' ' {
			dirty = true
			fmt.Fprintf(r.call.Stdout, "%c%c %s\n", x, y, name)
		}
	}
	for _, name := range untracked {
		dirty = true
		fmt.Fprintf(r.call.Stdout, "?? %s\n", name)
	}
	if !short && !dirty {
		fmt.Fprintln(r.call.Stdout, "nothing to commit, working tree clean")
	}
	return nil
}

func (r gitRepo) add(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("missing git add path. %s", gitAddUsage)
	}
	scopes := make([]string, 0, len(args))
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
		if previous, ok := directoryOnly[p]; ok {
			directoryOnly[p] = previous || needsDirectory
			continue
		}
		directoryOnly[p] = needsDirectory
		scopes = append(scopes, p)
	}
	if len(scopes) == 0 {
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
			for p := path.Dir(scope); p != r.root && r.owns(p); p = path.Dir(p) {
				if _, changed := state.Overlay[p]; changed || state.Index[p].Kind == vfs.File {
					paths[p] = vfs.Node{}
				}
			}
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
	staged := make(map[string]vfs.Node)
	blobs := make(map[string][]byte)
	for _, p := range gitPaths(paths) {
		base, err := r.base(ctx, p)
		if err != nil {
			return err
		}
		work, err := r.work(ctx, p)
		if err != nil {
			return err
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
	for id, data := range blobs {
		state.Blobs[id] = data
	}
	return nil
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
	paths := r.candidates(r.root)
	for _, p := range gitPaths(paths) {
		base, index, work, err := r.files(ctx, p)
		if err != nil {
			return err
		}
		if gitChange(base, index) != ' ' || gitChange(index, work) != ' ' {
			return fmt.Errorf("checkout would overwrite local changes: %s", r.relative(p))
		}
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
			fmt.Fprintf(r.call.Stdout, "Switched to branch %q\n", branch)
			return nil
		}
	}
	return fmt.Errorf("unknown branch %q. Use git branch --list to find an existing branch", branch)
}

func gitSubject(message string) string {
	var subject []string
	for _, line := range strings.Split(message, "\n") {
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

func (r gitRepo) printCommit(id, message string, oneLine bool) {
	if oneLine {
		fmt.Fprintf(r.call.Stdout, "%.12s %s\n", id, gitSubject(message))
		return
	}
	fmt.Fprintf(r.call.Stdout, "commit %s\n\n", id)
	for _, line := range strings.Split(strings.TrimSuffix(message, "\n"), "\n") {
		fmt.Fprintf(r.call.Stdout, "    %s\n", line)
	}
	fmt.Fprintln(r.call.Stdout)
}

func (r gitRepo) log(ctx context.Context, args []string) error {
	limit, oneLine := 10, false
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		switch {
		case arg == "--oneline":
			oneLine = true
			continue
		case arg == "-n" && len(args) > 0:
			arg, args = args[0], args[1:]
		case strings.HasPrefix(arg, "--max-count="):
			arg = strings.TrimPrefix(arg, "--max-count=")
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
	pending := r.call.FS.State.Pending[r.root]
	for i := len(pending) - 1; i >= 0 && limit > 0; i-- {
		r.printCommit(pending[i].ID, pending[i].Message, oneLine)
		limit--
	}
	if limit == 0 {
		return nil
	}
	commits, err := r.provider.Log(ctx, r.mount.Repository, r.mount.Commit, limit)
	if err != nil {
		return err
	}
	for i, commit := range commits {
		if i == limit {
			break
		}
		r.printCommit(commit.ID, commit.Message, oneLine)
	}
	return nil
}
