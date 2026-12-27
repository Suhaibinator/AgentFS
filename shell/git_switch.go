package shell

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

const (
	gitCheckoutUsage = "git checkout <branch>, git checkout <tag> or git checkout --detach <commit>"
	gitSwitchUsage   = "git switch <branch> or git switch --detach <tag|commit>"
	gitRefHint       = "Use git branch --list or git tag -l to find a ref"
)

// gitDetachedAdvice replaces git's advice.detachedHead paragraph: a detached
// HEAD in this workspace cannot hold commits.
const gitDetachedAdvice = `
You are in 'detached HEAD' state. You can look around and edit files, but
this workspace cannot commit or push here. Return to a branch with:

  git switch <branch>

`

// gitAbbrev abbreviates a commit ID for display.
func gitAbbrev(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// gitHeadLabel names a detached HEAD as git status and git branch do.
func gitHeadLabel(mount vfs.Mount) string {
	if mount.DetachedAt != "" {
		return mount.DetachedAt
	}
	return gitAbbrev(mount.Commit)
}

// gitTracking is the sentence git status prints about the checked-out branch.
// The mount's published branch is the upstream; nothing is fetched.
func gitTracking(branch string, ahead int) string {
	upstream := "origin/" + branch
	if ahead == 0 {
		return fmt.Sprintf("Your branch is up to date with '%s'.\n", upstream)
	}
	plural := "s"
	if ahead == 1 {
		plural = ""
	}
	return fmt.Sprintf("Your branch is ahead of '%s' by %d commit%s.\n  (use \"git push\" to publish your local commits)\n", upstream, ahead, plural)
}

type gitSwitchRequest struct {
	command  string // checkout or switch
	ref      string
	hasRef   bool
	detach   bool
	quiet    bool
	dashdash bool // checkout REF -- names a ref, not a path
}

func parseGitSwitch(command string, args []string) (gitSwitchRequest, error) {
	req := gitSwitchRequest{command: command}
	usage := gitCheckoutUsage
	if command == "switch" {
		usage = gitSwitchUsage
	}
	literal := false
	for i, arg := range args {
		switch {
		case literal:
		case arg == "--" && command == "switch":
			literal = true
			continue
		case arg == "--":
			// Paths after -- restore files, which is unsupported.
			if i != len(args)-1 {
				return req, gitArgumentError(command, args, usage)
			}
			req.dashdash = req.hasRef
			continue
		case arg == "-q" || arg == "--quiet":
			req.quiet = true
			continue
		case arg == "-d" || arg == "--detach":
			req.detach = true
			continue
		case arg != "-" && strings.HasPrefix(arg, "-"):
			return req, gitArgumentError(command, args, usage)
		}
		if req.hasRef {
			return req, gitArgumentError(command, args, usage)
		}
		req.ref, req.hasRef = arg, true
	}
	return req, nil
}

// gitTarget is a resolved checkout target.
type gitTarget struct {
	kind      string // head, branch, qualified (refs/heads/B), tag or commit
	commit    string
	name      string // the branch or tag name
	ambiguous bool   // multiple refs have this spelling
}

func gitHex(s string) bool {
	return s != "" && strings.Trim(strings.ToLower(s), "0123456789abcdef") == ""
}

// Both refs/heads/B and heads/B qualify a branch, and likewise for tags.
func gitQualifiedName(ref, prefix string) (string, bool) {
	if name, ok := strings.CutPrefix(strings.TrimPrefix(ref, "refs/"), prefix); ok && name != "" {
		return name, true
	}
	return ref, false
}

// gitRevisionSyntax reports refs that need revision parsing beyond a name.
func gitRevisionSyntax(ref string) bool {
	return ref == "@" || ref == "-" || strings.ContainsAny(ref, "~^:") || strings.Contains(ref, "@{") || strings.Contains(ref, "..")
}

func (r gitRepo) tagCommit(ctx context.Context, tag string) (string, bool, error) {
	if !scm.ValidTagName(tag) {
		return "", false, nil
	}
	id, err := r.provider.Resolve(ctx, r.mount.Repository, "refs/tags/"+tag)
	// A branch-only provider can explicitly decline tag resolution.
	// Keep branch reads available without suppressing real lookup errors.
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, scm.ErrUnsupported) {
		return "", false, nil
	}
	return id, err == nil, err
}

// Git tries a qualified spelling before interpreting the same string
// literally. For example, tags/release can also name refs/tags/tags/release.
func (r gitRepo) tagTarget(ctx context.Context, ref string) (gitTarget, bool, error) {
	tag, qualified := gitQualifiedName(ref, "tags/")
	id, ok, err := r.tagCommit(ctx, tag)
	if err != nil {
		return gitTarget{}, false, err
	}
	if ok {
		target := gitTarget{kind: "tag", name: tag, commit: id}
		if qualified {
			_, target.ambiguous, _ = r.tagCommit(ctx, ref)
		}
		return target, true, nil
	}
	if qualified {
		id, ok, err = r.tagCommit(ctx, ref)
	}
	return gitTarget{kind: "tag", name: ref, commit: id}, ok, err
}

func (r gitRepo) warnAmbiguous(ref string) error {
	return writeText(r.call.Stderr, fmt.Sprintf("warning: refname '%s' is ambiguous.\n", ref))
}

// resolveTarget finds what ref names, in git's order of preference: HEAD, a
// full commit ID, a branch, a qualified branch, a tag, then an abbreviated
// commit ID. A branch that is also a tag is marked ambiguous. found is false
// when nothing matches.
func (r gitRepo) resolveTarget(ctx context.Context, req gitSwitchRequest, ref string) (target gitTarget, found bool, err error) {
	if ref == "HEAD" {
		return gitTarget{kind: "head", commit: r.mount.Commit, name: r.mount.Branch}, true, nil
	}
	if gitRevisionSyntax(ref) {
		example := "git checkout <commit>"
		if req.command == "switch" {
			example = "git switch --detach <commit>"
		}
		return target, false, fmt.Errorf("unsupported git %s revision %q. Use git log -n 5 to find a commit ID, then %s", req.command, ref, example)
	}
	repo := r.mount.Repository
	commitID := func(prefix string) (string, bool, error) {
		prefix = strings.ToLower(prefix)
		id, err := r.provider.Resolve(ctx, repo, prefix)
		if errors.Is(err, fs.ErrNotExist) || (err == nil && !strings.HasPrefix(id, prefix)) {
			return "", false, nil
		}
		return id, err == nil, err
	}
	if gitHex(ref) && (len(ref) == 40 || len(ref) == 64) {
		if id, ok, err := commitID(ref); ok || err != nil {
			return gitTarget{kind: "commit", commit: id}, ok, err
		}
	}
	var branches []string
	listed := false
	branchCommit := func(name string) (string, bool, error) {
		// A detached mount has no branch, and an empty name is never one.
		if name != "" && name == r.mount.Branch {
			return r.mount.Commit, true, nil
		}
		if !listed {
			list, err := r.provider.Branches(ctx, repo)
			if err != nil {
				return "", false, err
			}
			branches, listed = list, true
		}
		if !slices.Contains(branches, name) {
			return "", false, nil
		}
		// A qualified ref keeps a same-named tag from winning.
		id, err := r.provider.Resolve(ctx, repo, "refs/heads/"+name)
		return id, err == nil, err
	}
	if id, ok, err := branchCommit(ref); ok || err != nil {
		if err != nil {
			return target, false, err
		}
		// Git warns when the name is also a tag or a qualified branch.
		// These lookups only affect the warning and a detached label.
		// A provider error must not block an already resolved branch.
		_, ambiguous, _ := r.tagTarget(ctx, ref)
		if name, ok := gitQualifiedName(ref, "heads/"); ok && !ambiguous {
			_, ambiguous, _ = branchCommit(name)
		}
		return gitTarget{kind: "branch", commit: id, name: ref, ambiguous: ambiguous}, true, nil
	}
	if name, ok := gitQualifiedName(ref, "heads/"); ok {
		if id, ok, err := branchCommit(name); ok || err != nil {
			if err != nil {
				return target, false, err
			}
			_, ambiguous, _ := r.tagCommit(ctx, ref)
			return gitTarget{kind: "qualified", commit: id, name: name, ambiguous: ambiguous}, true, nil
		}
	}
	// As in git, refs/tags/X wins over a remote-tracking spelling of X.
	if tag, ok, err := r.tagTarget(ctx, ref); ok || err != nil {
		return tag, ok, err
	}
	for _, prefix := range []string{"refs/remotes/", "remotes/", "origin/"} {
		if rest, ok := strings.CutPrefix(ref, prefix); ok {
			branch, ok := strings.CutPrefix(rest, "origin/")
			if prefix == "origin/" {
				branch, ok = rest, true
			}
			if !ok || branch == "" {
				branch = "<branch>"
			}
			return target, false, fmt.Errorf("unsupported git %s revision %q. The workspace reads branches from the remote, so use git %s --detach %s", req.command, ref, req.command, branch)
		}
	}
	if gitHex(ref) && len(ref) >= 4 && len(ref) != 40 && len(ref) != 64 {
		id, ok, err := commitID(ref)
		return gitTarget{kind: "commit", commit: id}, ok, err
	}
	return target, false, nil
}

// tracked reports whether pathspec names a file or directory in the
// mount's index or HEAD commit, which git checkout would restore.
func (r gitRepo) tracked(ctx context.Context, pathspec string) (bool, error) {
	p := r.call.FS.Abs(pathspec)
	if p == r.root || !r.owns(p) {
		return false, nil
	}
	if node, ok := r.call.FS.State.Index[p]; ok && node.Kind == vfs.File {
		return true, nil
	}
	if _, err := r.call.FS.BaseStat(ctx, p); err != nil {
		// Only the diagnostic depends on this, so a failed lookup reports
		// the pathspec error unless the call was canceled.
		return false, ctx.Err()
	}
	return true, nil
}

// fatal reports an error in git's format with git's exit status.
func (r gitRepo) fatal(status int, format string, args ...any) error {
	if err := writeText(r.call.Stderr, fmt.Sprintf(format, args...)); err != nil {
		return err
	}
	return Exit(status)
}

// subject returns the first line of a commit message for checkout feedback.
func (r gitRepo) subject(ctx context.Context, commit string) (string, error) {
	commits, err := r.provider.Log(ctx, r.mount.Repository, commit, 1)
	if err != nil {
		return "", err
	}
	if len(commits) == 0 {
		return "", fmt.Errorf("commit %s not found", gitAbbrev(commit))
	}
	return gitSubject(commits[0].Message), nil
}

// Only explicit Git commands may carry ignored files or working directories
// to another revision. Host commands such as gh pr checkout require a clean
// overlay and a working directory in the target.
type gitSwitchPolicy uint8

const (
	gitRequireClean gitSwitchPolicy = iota
	gitKeepIgnored
)

// checkout implements git checkout and git switch for branches and detached
// commits. Feedback goes to standard error as in git; the tracking sentence
// for a branch goes to standard output.
func (r gitRepo) checkout(ctx context.Context, command string, args []string, policy gitSwitchPolicy) error {
	req, err := parseGitSwitch(command, args)
	if err != nil {
		return err
	}
	if command == "switch" && !req.hasRef && !req.detach {
		return r.fatal(128, "fatal: missing branch or commit argument\n")
	}
	ref := req.ref
	if !req.hasRef {
		ref = "HEAD"
	}
	if ref == "" {
		if command == "switch" || req.dashdash {
			return r.fatal(128, "fatal: invalid reference: \n")
		}
		return r.fatal(128, "fatal: empty string is not a valid pathspec. please use . instead if you meant to match all paths\n")
	}
	target, found, err := r.resolveTarget(ctx, req, ref)
	if err != nil {
		return err
	}
	if !found {
		switch {
		case command == "switch" || req.dashdash:
			return r.fatal(128, "fatal: invalid reference: %s\n", ref)
		case req.detach:
			return r.fatal(128, "fatal: git checkout: --detach does not take a path argument '%s'\n", ref)
		}
		if tracked, err := r.tracked(ctx, ref); err != nil || tracked {
			if err != nil {
				return err
			}
			p := r.relative(r.call.FS.Abs(ref))
			return fmt.Errorf("unsupported git checkout path %q: this workspace cannot restore files with git checkout. Use git show HEAD:%s > %s to discard edits", ref, p, ref)
		}
		return r.fatal(1, "error: pathspec '%s' did not match any file(s) known to git. %s\n", ref, gitRefHint)
	}
	if target.ambiguous {
		// Git warns even with --quiet and before refusing a non-branch.
		if err := r.warnAmbiguous(ref); err != nil {
			return err
		}
	}
	if command == "switch" && !req.detach && target.kind != "branch" {
		got := "'" + ref + "'"
		switch {
		case target.ambiguous || target.kind == "commit":
			got = "commit " + got
		case target.kind == "tag":
			got = "tag '" + target.name + "'"
		case target.kind == "qualified" || (target.kind == "head" && target.name != ""):
			got = "'refs/heads/" + target.name + "'"
		}
		return r.fatal(128, "fatal: a branch is expected, got %s\nhint: If you want to detach HEAD at the commit, try again with the --detach option.\n", got)
	}
	current := r.mount
	if target.kind == "head" && !req.detach {
		// Checking out HEAD changes nothing; on a branch git reports tracking.
		if req.quiet || current.Branch == "" {
			return nil
		}
		return writeText(r.call.Stdout, gitTracking(current.Branch, len(r.call.FS.State.Pending[r.root])))
	}
	next := current
	next.Commit, next.Branch, next.DetachedAt = target.commit, "", ""
	switch {
	case target.kind == "branch" && !req.detach:
		next.Branch = target.name
	case target.ambiguous:
		// Git cannot name an ambiguous ref, so it shows the commit.
	case target.kind == "branch" || target.kind == "qualified":
		next.DetachedAt = "refs/heads/" + target.name
	case target.kind == "tag":
		next.DetachedAt = target.name
	}
	if next.DetachedAt != "" && !vfs.ValidDetachedLabel(next.DetachedAt) {
		return fmt.Errorf("cannot record %q as the detached HEAD label. Check out its commit ID instead with git %s --detach <commit>", next.DetachedAt, command)
	}
	// Collect commit subjects before the state changes, so that a provider
	// failure leaves the workspace where it was.
	var newSubject, oldSubject string
	feedback := func(ctx context.Context) error {
		if req.quiet {
			return nil
		}
		var err error
		if next.Branch == "" {
			if newSubject, err = r.subject(ctx, next.Commit); err != nil {
				return err
			}
		}
		if current.Branch == "" && current.Commit != next.Commit {
			oldSubject, err = r.subject(ctx, current.Commit)
		}
		return err
	}
	if err := r.switchMount(ctx, next, policy, feedback); err != nil {
		return err
	}
	if req.quiet {
		return nil
	}
	same := gitSameHead(current, next)
	var text strings.Builder
	if current.Branch == "" && current.Commit != next.Commit {
		fmt.Fprintf(&text, "Previous HEAD position was %s %s\n", gitAbbrev(current.Commit), oldSubject)
	}
	if next.Branch == "" {
		if current.Branch != "" && !req.detach {
			fmt.Fprintf(&text, "Note: switching to '%s'.\n%s", ref, gitDetachedAdvice)
		}
		fmt.Fprintf(&text, "HEAD is now at %s %s\n", gitAbbrev(next.Commit), newSubject)
		return writeText(r.call.Stderr, text.String())
	}
	if same {
		fmt.Fprintf(&text, "Already on '%s'\n", next.Branch)
	} else {
		fmt.Fprintf(&text, "Switched to branch '%s'\n", next.Branch)
	}
	if err := writeText(r.call.Stderr, text.String()); err != nil {
		return err
	}
	return writeText(r.call.Stdout, gitTracking(next.Branch, len(r.call.FS.State.Pending[r.root])))
}

// gitSameHead reports whether next leaves HEAD where it is: on the same
// branch, or detached at the same commit, in which case git keeps the
// existing detached label.
func gitSameHead(current, next vfs.Mount) bool {
	return current.Provider == next.Provider && current.Repository == next.Repository &&
		current.Commit == next.Commit && current.Branch == next.Branch
}

// A directory implied by an ignored file or a working directory would
// disappear when its last child was removed. Record each missing ancestor
// explicitly, stopping before the first existing target directory.
type gitSwitchDirs map[string]bool

func (dirs gitSwitchDirs) add(dir, parent string) {
	for ; dir != parent && !dirs[dir]; dir = path.Dir(dir) {
		dirs[dir] = true
	}
}

// ignoredSwitchParent checks an untracked file against the current ignore
// rules before consulting the target tree.
func (r gitRepo) ignoredSwitchParent(ctx context.Context, next vfs.Mount, ignores *gitIgnores, p string) (string, error) {
	if ignored, err := ignores.ignored(ctx, p); err != nil || !ignored {
		return "", err
	}
	return r.switchPathParent(ctx, next, p)
}

// switchPathParent returns the nearest existing directory above a path
// that can be kept in the same repository. An empty result means the path
// would cover a target entry or descend through a file, symlink or gitlink.
func (r gitRepo) switchPathParent(ctx context.Context, next vfs.Mount, p string) (string, error) {
	dir := ""
	for part := range strings.SplitSeq(r.relative(p), "/") {
		entry, found, err := scm.LookupEntry(ctx, r.provider, next.Repository, next.Commit, dir, part)
		if err != nil {
			return "", err
		}
		if !found {
			return path.Join(r.root, dir), nil
		}
		if !entry.Mode.IsDir() {
			return "", nil
		}
		dir = path.Join(dir, part)
	}
	return "", nil
}

// Git leaves the working directory in place when a switch removes its last
// tracked file. In an explicit same-repository switch we can keep it as a
// private directory. Host checkouts require it to exist in the target tree.
// Check the invoking shell and every suspended shell before changing state.
func (r gitRepo) switchWorkingDirs(ctx context.Context, next vfs.Mount, allowPrivate bool, private gitSwitchDirs) error {
	dirs := []string{r.call.FS.State.Cwd}
	if shell := r.call.shell; shell != nil {
		for cwd := range shell.savedCwds {
			dirs = append(dirs, *cwd)
		}
		slices.Sort(dirs)
	}
	provider := r.provider
	if next.Provider != r.mount.Provider {
		provider = r.call.FS.Provider(next.Provider)
		if provider == nil {
			return fmt.Errorf("Git provider %q unavailable", next.Provider)
		}
	}
	for _, dir := range slices.Compact(dirs) {
		// The virtual device directory is independent of a root mount.
		if dir == r.root || !gitWithin(dir, r.root) || dir == path.Dir(vfs.NullDevice) {
			continue
		}
		_, err := provider.ReadDir(ctx, next.Repository, next.Commit, r.relative(dir))
		if err == nil {
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if allowPrivate && !gitWithin(dir, path.Dir(vfs.NullDevice)) {
			parent, err := r.switchPathParent(ctx, next, dir)
			if err != nil {
				return err
			}
			if parent != "" {
				private.add(dir, parent)
				continue
			}
		}
		if next.Branch != "" {
			return fmt.Errorf("branch %q does not contain the current directory %s", next.Branch, dir)
		}
		return fmt.Errorf("commit %s does not contain the current directory %s", gitAbbrev(next.Commit), dir)
	}
	return nil
}

// A checkout replaces changed entries. Descriptors for those entries keep
// their old bytes, while descriptors for unchanged paths remain attached.
// Collect the changes before the switch so a failed checkout affects none.
func (r gitRepo) replacedOpenFiles(ctx context.Context, next vfs.Mount, keep map[string]bool) ([]string, error) {
	sameRepo := r.mount.Provider == next.Provider && r.mount.Repository == next.Repository
	if r.call.shell == nil || sameRepo && r.mount.Commit == next.Commit {
		return nil, nil
	}
	var replaced []string
	for p := range r.call.shell.files {
		if keep[p] || !r.owns(p) {
			continue
		}
		if !sameRepo {
			replaced = append(replaced, p)
			continue
		}
		changed, err := r.openFileChanged(ctx, next, p)
		if err != nil {
			return nil, err
		}
		if changed {
			replaced = append(replaced, p)
		}
	}
	return replaced, nil
}

// Within one repository, matching IDs and modes prove a regular file is
// unchanged. Different or unknown IDs still require comparing the bytes.
func (r gitRepo) openFileChanged(ctx context.Context, next vfs.Mount, p string) (bool, error) {
	base, err := r.call.FS.BaseTreeStat(ctx, p)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	target, found, lookupErr := scm.LookupTreeEntry(ctx, r.provider, next.Repository, next.Commit, r.relative(path.Dir(p)), path.Base(p))
	if lookupErr == nil && found && base.Mode.IsRegular() && base.Mode == target.Mode && base.OID != "" && base.OID == target.OID {
		return false, nil
	}
	// Preserve the old read error first and reuse both metadata lookups.
	old, err := r.baseEntry(ctx, p, base.Entry())
	if err != nil {
		return false, err
	}
	if errors.Is(lookupErr, fs.ErrNotExist) {
		return old.found, nil
	}
	if lookupErr != nil || !found {
		return old.found, lookupErr
	}
	file, err := r.remoteFile(ctx, next.Commit, r.relative(p), target.Entry())
	if err != nil {
		return false, err
	}
	return gitChange(old, file) != ' ', nil
}

// switchMount moves the mount's HEAD to next if no working changes, staged
// changes or unpublished commits would be lost. Only ignored untracked files
// can be kept, within the same repository and after checking the target tree.
// All active working directories must remain usable. ready runs
// after those checks and before any change, and its error leaves the state
// untouched. When next leaves HEAD where it is, nothing changes. switchMount
// never writes output.
func (r gitRepo) switchMount(ctx context.Context, next vfs.Mount, policy gitSwitchPolicy, ready func(context.Context) error) error {
	if gitSameHead(r.mount, next) {
		if ready != nil {
			return ready(ctx)
		}
		return nil
	}
	state := r.call.FS.State
	if len(state.Pending[r.root]) != 0 || len(r.index()) != 0 {
		return fmt.Errorf("checkout requires an empty index and no unpublished commits")
	}
	var ignores *gitIgnores
	allowPrivate := policy == gitKeepIgnored && next.Provider == r.mount.Provider && next.Repository == r.mount.Repository
	if allowPrivate {
		ignores = r.ignores()
	}
	keep := make(map[string]bool)
	privateDirs := make(gitSwitchDirs)
	for _, p := range gitPaths(r.candidates(r.root)) {
		// A private directory may be empty or no longer be the cwd.
		// It yields to an incoming tracked entry. A directory replacing
		// a tracked file must still go through the dirty-file check.
		if allowPrivate && state.Overlay[p].Kind == vfs.Dir {
			entry, err := r.call.FS.BaseStat(ctx, p)
			switch {
			case errors.Is(err, fs.ErrNotExist):
				parent, err := r.switchPathParent(ctx, next, p)
				if err != nil {
					return err
				}
				if parent != "" {
					privateDirs.add(p, parent)
				}
				continue
			case err != nil:
				return err
			case entry.Mode.IsDir():
				continue
			}
		}
		base, index, work, err := r.files(ctx, p)
		if err != nil {
			return err
		}
		if gitChange(base, index) == ' ' && gitChange(index, work) == ' ' {
			continue
		}
		parent := ""
		if ignores != nil && !base.found && !index.found && work.found && state.Overlay[p].Kind == vfs.File {
			parent, err = r.ignoredSwitchParent(ctx, next, ignores, p)
			if err != nil {
				return err
			}
		}
		if parent == "" {
			return fmt.Errorf("checkout would overwrite local changes: %s", r.relative(p))
		}
		privateDirs.add(path.Dir(p), parent)
		// Retain private parent directories and their modification times.
		for name := p; !keep[name]; name = path.Dir(name) {
			keep[name] = true
			if name == r.root {
				break
			}
		}
	}
	if err := r.switchWorkingDirs(ctx, next, allowPrivate, privateDirs); err != nil {
		return err
	}
	maps.Copy(keep, privateDirs)
	replaced, err := r.replacedOpenFiles(ctx, next, keep)
	if err != nil {
		return err
	}
	if ready != nil {
		if err := ready(ctx); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	state.Mounts[r.root] = next
	for _, p := range replaced {
		r.call.shell.files.unlink(p)
	}
	for p, node := range state.Overlay {
		if r.owns(p) && (!keep[p] || node.Kind == vfs.Delete) {
			delete(state.Overlay, p)
		}
	}
	for p := range state.Modified {
		if r.owns(p) && !keep[p] {
			delete(state.Modified, p)
		}
	}
	for dir := range privateDirs {
		if state.Overlay[dir].Kind != vfs.Dir {
			state.Overlay[dir] = vfs.Node{Kind: vfs.Dir, Mode: fs.ModeDir | 0755}
		}
	}
	return nil
}
