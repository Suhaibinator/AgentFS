package gh

// Owner: G2 (pr-write). gh pr create, edit, ready, comment, review, merge,
// close, reopen and checkout.
//
// Flags, help text, messages and exit statuses follow GitHub CLI v2.106.1
// (MIT License, Copyright (c) 2019 GitHub Inc., github.com/cli/cli
// pkg/cmd/pr/{create,edit,ready,comment,review,merge,close,reopen,checkout}
// and pkg/cmd/pr/shared) without a terminal: create and edit print the pull
// request URL, comment prints the comment URL, review and merge print
// nothing on success, and ready, close and reopen report on standard error.
//
// Policy: create, edit, ready, comment and review are Write (allowed unless
// the host is read-only). merge, close and reopen are Gated and need the
// host to enable them; so do "pr merge --admin", "pr merge --delete-branch"
// and "pr close --delete-branch". checkout only changes the mount (Read).
//
// Retry safety: create treats an open pull request for the same head and
// base, with the same title and body, opened by the viewer within the retry
// window, as its own; comment uses CreateCommentOnce; review looks for an
// identical review by the viewer within the window; edit, ready, merge,
// close and reopen read the current state and skip work already done.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/vfs"
)

// maxBodyBytes bounds --body-file input. GitHub limits bodies to 65536
// characters, so anything larger is refused by the API anyway.
const maxBodyBytes = 1 << 20

func init() {
	AddCommand(Spec{
		Path: "pr create", Aliases: []string{"new"}, Short: "Create a pull request",
		Long: "Create a pull request on GitHub.\n\n" +
			"Upon success, the URL of the created pull request will be printed.\n\n" +
			"The head branch defaults to the branch of the current mount. Its commits must be\n" +
			"published first: gh pr create refuses to run while the mount has unpushed local\n" +
			"commits, so run `git push` before it. Use `--head` to name another branch of the\n" +
			"repository. Heads in forks (`--head <user>:<branch>`) are not supported in AgentFS.\n\n" +
			"Pass the title and body with `--title` and `--body` (or `--body-file`, read from the\n" +
			"virtual filesystem or from standard input with \"-\"), or use `--fill` to autofill\n" +
			"them from the commits. Values from `--title` and `--body` take precedence over\n" +
			"autofilled content.\n\n" +
			"The base branch defaults to the repository's default branch.\n\n" +
			"Link an issue to the pull request by referencing the issue in the body of the pull\n" +
			"request. If the body text mentions `Fixes #123` or `Closes #123`, the referenced issue\n" +
			"will automatically get closed when the pull request gets merged.\n\n" +
			"By default, users with write access to the base repository can push new commits to the\n" +
			"head branch of the pull request. Disable this with `--no-maintainer-edit`.",
		Example: "$ gh pr create --title \"The bug is fixed\" --body \"Everything works again\"\n" +
			"$ gh pr create --reviewer monalisa,hubot  --reviewer myorg/team-name\n" +
			"$ gh pr create --base develop --head feature\n" +
			"$ gh pr create --fill --draft",
		Access: Write, RepoFlag: true, WebFlag: true, EditorFlag: true, Args: NoArgs, Setup: setupPRCreate,
	})
	AddCommand(Spec{
		Path: "pr edit", Use: "[<number> | <url> | <branch>]", Short: "Edit a pull request",
		Long: "Edit a pull request.\n\n" +
			"Without an argument, the pull request that belongs to the current branch\n" +
			"is selected.\n\n" +
			"The `--add-assignee` and `--remove-assignee` flags support the special value\n" +
			"`@me` to assign or unassign yourself.",
		Example: "$ gh pr edit 23 --title \"I found a bug\" --body \"Nothing works\"\n" +
			"$ gh pr edit 23 --body-file body.txt\n" +
			"$ gh pr edit 23 --add-label \"bug,help wanted\" --remove-label \"core\"\n" +
			"$ gh pr edit 23 --add-reviewer monalisa,hubot --remove-reviewer myorg/team-name\n" +
			"$ gh pr edit 23 --add-assignee \"@me\" --remove-assignee monalisa,hubot\n" +
			"$ gh pr edit 23 --milestone \"Version 1\"\n" +
			"$ gh pr edit 23 --remove-milestone",
		Access: Write, RepoFlag: true, Args: MaxArgs(1), Setup: setupPREdit,
	})
	AddCommand(Spec{
		Path: "pr ready", Use: "[<number> | <url> | <branch>]", Short: "Mark a pull request as ready for review",
		Long: "Mark a pull request as ready for review.\n\n" +
			"Without an argument, the pull request that belongs to the current branch\n" +
			"is marked as ready.\n\n" +
			"If supported by your plan, convert to draft with `--undo`",
		Access: Write, RepoFlag: true, Args: MaxArgs(1), Setup: setupPRReady,
	})
	AddCommand(Spec{
		Path: "pr comment", Use: "[<number> | <url> | <branch>]", Short: "Add a comment to a pull request",
		Long: "Add a comment to a GitHub pull request.\n\n" +
			"Pass the comment text with `--body` or `--body-file` (read from the virtual\n" +
			"filesystem, or from standard input with \"-\").",
		Example: "$ gh pr comment 13 --body \"Hi from GitHub CLI\"",
		Access:  Write, RepoFlag: true, WebFlag: true, EditorFlag: true, Args: MaxArgs(1), Setup: setupPRComment,
	})
	AddCommand(Spec{
		Path: "pr review", Use: "[<number> | <url> | <branch>]", Short: "Add a review to a pull request",
		Long: "Add a review to a pull request.\n\n" +
			"Without an argument, the pull request that belongs to the current branch is reviewed.",
		Example: "# Approve the pull request of the current branch\n" +
			"$ gh pr review --approve\n\n" +
			"# Leave a review comment for the current branch\n" +
			"$ gh pr review --comment -b \"interesting\"\n\n" +
			"# Request changes on a specific pull request\n" +
			"$ gh pr review 123 -r -b \"needs more ASCII art\"",
		Access: Write, RepoFlag: true, Args: MaxArgs(1), Setup: setupPRReview,
	})
	AddCommand(Spec{
		Path: "pr merge", Use: "[<number> | <url> | <branch>]", Short: "Merge a pull request",
		Long: "Merge a pull request on GitHub.\n\n" +
			"Without an argument, the pull request that belongs to the current branch\n" +
			"is selected.\n\n" +
			"The host must enable `gh pr merge` for the session; `--admin` and `--delete-branch`\n" +
			"need their own permission. Auto-merge (`--auto`) is not supported in AgentFS.",
		Access: Gated, RepoFlag: true, Args: MaxArgs(1), Setup: setupPRMerge,
	})
	AddCommand(Spec{
		Path: "pr close", Use: "{<number> | <url> | <branch>}", Short: "Close a pull request",
		Long: "Close a pull request.\n\n" +
			"The host must enable `gh pr close` for the session; `--delete-branch` needs its\n" +
			"own permission.",
		Access: Gated, RepoFlag: true, Args: exactArgs(1, "cannot close pull request: number, url, or branch required"), Setup: setupPRClose,
	})
	AddCommand(Spec{
		Path: "pr reopen", Use: "{<number> | <url> | <branch>}", Short: "Reopen a pull request",
		Long:   "Reopen a pull request.\n\nThe host must enable `gh pr reopen` for the session.",
		Access: Gated, RepoFlag: true, Args: ExactArgs(1), Setup: setupPRReopen,
	})
	AddCommand(Spec{
		Path: "pr checkout", Aliases: []string{"co"}, Use: "[<number> | <url> | <branch>]",
		Short: "Check out a pull request in the current mount",
		Long: "Check out a pull request's head branch in the mount of the current directory,\n" +
			"as `git checkout BRANCH` does: the index must be empty, no local commits may be\n" +
			"unpushed and the working tree must be clean. When the mount is already on that\n" +
			"branch, a clean mount moves to the branch's current tip, as `git merge --ff-only`\n" +
			"does. Pull requests from forks cannot be checked out in AgentFS.",
		Example: "$ gh pr checkout 32\n" +
			"$ gh pr checkout https://github.com/OWNER/REPO/pull/32\n" +
			"$ gh pr checkout feature",
		Access: Read, RepoFlag: true, Args: MaxArgs(1), Setup: setupPRCheckout,
	})
}

// exactArgs is gh's cmdutil.ExactArgs: too many arguments, or msg.
func exactArgs(n int, msg string) func([]string) error {
	return func(args []string) error {
		if len(args) > n {
			return FlagErrorf("too many arguments")
		}
		if len(args) < n {
			return FlagErrorf("%s", msg)
		}
		return nil
	}
}

// quoted sets a flag's value name from a `backquoted` word in its usage, as
// pflag's UnquoteUsage does for help output.
func quoted(f *Flag) *Flag {
	if i := strings.IndexByte(f.Usage, '`'); i >= 0 {
		if j := strings.IndexByte(f.Usage[i+1:], '`'); j >= 0 {
			f.ValueName = f.Usage[i+1 : i+1+j]
			f.Usage = f.Usage[:i] + f.ValueName + f.Usage[i+2+j:]
		}
	}
	return f
}

// readBodyFile reads --body-file: "-" is standard input, anything else a
// file of the virtual filesystem (never a host file).
func readBodyFile(ctx context.Context, inv *Invocation, name string) (string, error) {
	if name == "-" {
		return inv.ReadStdin(maxBodyBytes)
	}
	data, err := inv.Call.FS.ReadFile(ctx, name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("open %s: no such file or directory", name)
		}
		return "", err
	}
	if len(data) > maxBodyBytes {
		return "", fmt.Errorf("%s exceeds %d bytes", name, maxBodyBytes)
	}
	return string(data), nil
}

// repoFlagWithoutArgument is gh's check for commands that cannot use the
// current branch of another repository.
func repoFlagWithoutArgument(inv *Invocation, args []string) error {
	if inv.Flags.Changed("repo") && len(args) == 0 {
		return FlagErrorf("argument required when using the --repo flag")
	}
	return nil
}

// cwdMount returns the current directory's mount when it holds repo.
func cwdMount(inv *Invocation, repo *Repo) (string, *vfs.Mount, bool) {
	fsys := inv.Call.FS
	root, mount, ok := fsys.MountFor(fsys.Abs("."))
	if !ok || !strings.EqualFold(mount.Repository, repo.FullName()) {
		return "", nil, false
	}
	forge, ok := scm.AsForge(fsys.Provider(mount.Provider))
	if !ok || !strings.EqualFold(forge.ForgeHost(), repo.Host) {
		return "", nil, false
	}
	return root, &mount, true
}

// pullWriter returns the pull request writer of repo's forge.
func pullWriter(inv *Invocation, repo *Repo) (scm.PullRequestWriter, error) {
	return Capability[scm.PullRequestWriter](inv, repo)
}

// findPull resolves a "[<number> | <url> | <branch>]" argument (empty means
// the current mount's branch) to a pull request, as gh's finder does.
func findPull(ctx context.Context, inv *Invocation, arg string) (*Repo, scm.PullRequestWriter, *scm.PullRequestTarget, error) {
	var sel *Selector
	if arg == "" {
		repo, err := inv.Repo(ctx)
		if err != nil {
			return nil, nil, nil, err
		}
		branch, err := inv.CurrentBranch(ctx)
		if err != nil {
			return nil, nil, nil, err
		}
		sel = &Selector{Branch: branch, Repo: repo}
	} else {
		var err error
		if sel, err = inv.ParseSelector(ctx, arg, "pull", true); err != nil {
			return nil, nil, nil, err
		}
	}
	w, err := pullWriter(inv, sel.Repo)
	if err != nil {
		return nil, nil, nil, err
	}
	if sel.Number > 0 {
		pr, err := w.PullRequestTarget(ctx, sel.Repo.FullName(), sel.Number)
		if err != nil {
			return nil, nil, nil, err
		}
		return sel.Repo, w, pr, nil
	}
	qualified := sel.Branch
	if sel.HeadOwner != "" {
		qualified = sel.HeadOwner + ":" + sel.Branch
	}
	list, err := w.PullRequestTargetsForHead(ctx, sel.Repo.FullName(), sel.Branch, nil)
	if err != nil {
		return nil, nil, nil, err
	}
	prs := slices.Clone(list.PullRequests)
	slices.SortStableFunc(prs, func(a, b scm.PullRequestTarget) int {
		switch {
		case a.State == "OPEN" && b.State != "OPEN":
			return -1
		case a.State != "OPEN" && b.State == "OPEN":
			return 1
		}
		return 0
	})
	for i := range prs {
		pr := &prs[i]
		if pr.HeadLabel() != qualified {
			continue
		}
		// gh skips closed and merged pull requests whose head is the
		// default branch (cli/cli#4263).
		if pr.State == "OPEN" || list.DefaultBranch != qualified {
			return sel.Repo, w, pr, nil
		}
	}
	return nil, nil, nil, fmt.Errorf("no pull requests found for branch %q", qualified)
}

// viewerLogin returns the account the forge acts as.
func viewerLogin(ctx context.Context, repo *Repo) (string, error) {
	viewer, err := repo.Forge.Viewer(ctx)
	if err != nil {
		return "", err
	}
	return viewer.Login, nil
}

// replaceSpecialLogins replaces "@me" with the viewer's login, as gh does,
// and refuses "@copilot", which AgentFS does not support.
func replaceSpecialLogins(ctx context.Context, repo *Repo, logins []string) ([]string, error) {
	out := make([]string, 0, len(logins))
	for _, login := range logins {
		switch strings.ToLower(login) {
		case "@me":
			me, err := viewerLogin(ctx, repo)
			if err != nil {
				return nil, err
			}
			login = me
		case "@copilot":
			return nil, Unsupportedf("@copilot is not supported in AgentFS")
		}
		out = append(out, login)
	}
	return out, nil
}

func containsFold(list []string, s string) bool {
	return slices.ContainsFunc(list, func(v string) bool { return strings.EqualFold(v, s) })
}

// missingFold returns the items of want that have is missing.
func missingFold(want, have []string) []string {
	var out []string
	for _, w := range want {
		if !containsFold(have, w) && !containsFold(out, w) {
			out = append(out, w)
		}
	}
	return out
}

// presentFold returns the items of want that have holds.
func presentFold(want, have []string) []string {
	var out []string
	for _, w := range want {
		if containsFold(have, w) && !containsFold(out, w) {
			out = append(out, w)
		}
	}
	return out
}

// switchMountQuietly switches the current mount to branch with git
// switch's preconditions, discarding its progress output. Git's diagnostics
// are passed through when the switch fails.
func switchMountQuietly(ctx context.Context, inv *Invocation, branch string) error {
	var diagnostics bytes.Buffer
	call := *inv.Call
	call.Stdout, call.Stderr = io.Discard, &diagnostics
	err := shell.CheckoutBranch(ctx, &call, branch)
	if err != nil {
		_, _ = inv.Stderr.Write(diagnostics.Bytes())
	}
	return err
}

// ---- gh pr create ----

type prCreateOptions struct {
	assignees, attach, labels, projects, reviewers []string
	base, body, bodyFile, head, milestone, recover string
	template, title                                string
	draft, dryRun, fill, fillFirst, fillVerbose    bool
	noMaintainerEdit                               bool
}

func setupPRCreate(f *FlagSet) Runner {
	o := &prCreateOptions{}
	quoted(f.StringSlice(&o.assignees, "assignee", "a", nil, "Assign people by their `login`. Use \"@me\" to self-assign."))
	quoted(f.StringArray(&o.attach, "attach", "", nil, "Attach an image or video `file` (not supported in AgentFS)"))
	quoted(f.String(&o.base, "base", "B", "", "The `branch` into which you want your code merged"))
	f.String(&o.body, "body", "b", "", "Body for the pull request")
	quoted(f.String(&o.bodyFile, "body-file", "F", "", "Read body text from `file` (use \"-\" to read from standard input)"))
	f.Bool(&o.draft, "draft", "d", false, "Mark pull request as a draft")
	f.Bool(&o.dryRun, "dry-run", "", false, "Print details instead of creating the PR")
	f.Bool(&o.fill, "fill", "f", false, "Use commit info for title and body")
	f.Bool(&o.fillFirst, "fill-first", "", false, "Use first commit info for title and body")
	f.Bool(&o.fillVerbose, "fill-verbose", "", false, "Use commits msg+body for description")
	quoted(f.String(&o.head, "head", "H", "", "The `branch` that contains commits for your pull request (default [current branch])"))
	quoted(f.StringSlice(&o.labels, "label", "l", nil, "Add labels by `name`"))
	quoted(f.String(&o.milestone, "milestone", "m", "", "Add the pull request to a milestone by `name`"))
	f.Bool(&o.noMaintainerEdit, "no-maintainer-edit", "", false, "Disable maintainer's ability to modify pull request")
	quoted(f.StringSlice(&o.projects, "project", "p", nil, "Add the pull request to projects by `title` (not supported in AgentFS)"))
	f.String(&o.recover, "recover", "", "", "Recover input from a failed run of create (not supported in AgentFS)")
	quoted(f.StringSlice(&o.reviewers, "reviewer", "r", nil, "Request reviews from people or teams by their `handle`"))
	quoted(f.String(&o.template, "template", "T", "", "Template `file` to use as starting body text (not supported in AgentFS)"))
	f.String(&o.title, "title", "t", "", "Title for the pull request")
	return func(ctx context.Context, inv *Invocation, _ []string) error { return prCreate(ctx, inv, o) }
}

func prCreate(ctx context.Context, inv *Invocation, o *prCreateOptions) error {
	switch {
	case o.recover != "":
		return FlagErrorf("`--recover` only supported when running interactively")
	case o.fill && o.fillFirst:
		return FlagErrorf("`--fill` is not supported with `--fill-first`")
	case o.fillVerbose && o.fillFirst:
		return FlagErrorf("`--fill-verbose` is not supported with `--fill-first`")
	case o.fillVerbose && o.fill:
		return FlagErrorf("`--fill-verbose` is not supported with `--fill`")
	}
	titleProvided, bodyProvided := inv.Flags.Changed("title"), inv.Flags.Changed("body")
	if o.bodyFile != "" {
		body, err := readBodyFile(ctx, inv, o.bodyFile)
		if err != nil {
			return err
		}
		o.body, bodyProvided = body, true
	}
	if o.template != "" && bodyProvided {
		return FlagErrorf("`--template` is not supported when using `--body` or `--body-file`")
	}
	autofill := o.fill || o.fillFirst || o.fillVerbose
	if !autofill && (!titleProvided || !bodyProvided) {
		return PromptError("must provide `--title` and `--body` (or `--fill` or `fill-first` or `--fillverbose`) when not running interactively")
	}
	switch {
	case len(o.attach) > 0:
		return Unsupportedf("--attach is not supported in AgentFS: uploading files is not available")
	case o.template != "":
		return Unsupportedf("--template is not supported in AgentFS; pass the body with --body or --body-file")
	case len(o.projects) > 0:
		return Unsupportedf("--project is not supported in AgentFS")
	}

	repo, err := inv.Repo(ctx)
	if err != nil {
		return err
	}
	w, err := pullWriter(inv, repo)
	if err != nil {
		return err
	}
	if o.head == "" {
		// gh warns about work the pull request will not contain when it
		// uses the current branch.
		if _, _, inMount := cwdMount(inv, repo); inMount {
			if n, err := shell.UncommittedChangeCount(ctx, inv.Call); err == nil && n > 0 {
				fmt.Fprintf(inv.Stderr, "Warning: %s\n", Pluralize(n, "uncommitted change"))
			}
		}
	}
	headBranch, qualified, err := createHead(inv, repo, o.head)
	if err != nil {
		return err
	}
	if err := refuseUnpushed(inv, repo, headBranch); err != nil {
		return err
	}
	base := o.base
	if base == "" {
		info, err := repo.Forge.Repository(ctx, repo.FullName(), []string{"defaultBranchRef"})
		if err != nil {
			return err
		}
		base = info.DefaultBranchRef.Name
	}
	if !strings.Contains(qualified, ":") && headBranch == base {
		return fmt.Errorf("head branch %q is the same as base branch %q, cannot create a pull request", headBranch, base)
	}
	assignees, err := replaceSpecialLogins(ctx, repo, o.assignees)
	if err != nil {
		return err
	}
	reviewers, err := replaceSpecialLogins(ctx, repo, o.reviewers)
	if err != nil {
		return err
	}
	title, body := o.title, o.body
	if autofill {
		commits, err := w.CompareCommits(ctx, repo.FullName(), base, headBranch, 0)
		if err != nil {
			return fmt.Errorf("could not compute title or body defaults: %w", err)
		}
		if len(commits) == 0 {
			return fmt.Errorf("could not compute title or body defaults: could not find any commits between %s and %s", base, headBranch)
		}
		title, body = fillTitleBody(headBranch, commits, o.fillFirst, o.fillVerbose)
		if titleProvided {
			title = o.title
		}
		if bodyProvided {
			body = o.body
		}
	}
	in := scm.PullRequestCreate{
		Title: title, Body: body, Base: base, Head: qualified, Draft: o.draft,
		MaintainerCanModify: !o.noMaintainerEdit, Labels: o.labels, Reviewers: reviewers, Assignees: assignees,
		Milestone: o.milestone,
	}
	if title == "" {
		return errors.New("pull request title must not be blank")
	}
	if o.dryRun {
		return renderCreateDryRun(inv.Stdout, in)
	}

	prior, err := priorCreate(ctx, inv, w, repo, headBranch, qualified, base, in)
	if err != nil {
		return err
	}
	if prior != nil {
		if prior.State == "OPEN" {
			return finishOwnCreate(ctx, inv, w, repo, prior, in)
		}
		_, err := fmt.Fprintln(inv.Stdout, prior.URL)
		return err
	}
	existing, err := openPullForHead(ctx, w, repo, headBranch, qualified, base)
	if err != nil {
		return fmt.Errorf("error checking for existing pull request: %w", err)
	}
	if existing != nil {
		if mine, err := ownCreate(ctx, inv, repo, existing, in); err != nil || mine {
			if err != nil {
				return err
			}
			return finishOwnCreate(ctx, inv, w, repo, existing, in)
		}
		return fmt.Errorf("a pull request for branch %q into branch %q already exists:\n%s", qualified, base, existing.URL)
	}

	pr, err := w.CreatePullRequest(ctx, repo.FullName(), in)
	if pr != nil {
		if _, werr := fmt.Fprintln(inv.Stdout, pr.URL); werr != nil {
			return werr
		}
	}
	switch {
	case err == nil:
		return nil
	case pr != nil:
		return fmt.Errorf("pull request update failed: %w", err)
	case errors.Is(err, scm.ErrUnknownMetadata):
		return err
	case errors.Is(err, scm.ErrAlreadyExists):
		// A retried attempt whose create was accepted but whose response was
		// lost finds its own pull request here.
		if existing, ferr := openPullForHead(ctx, w, repo, headBranch, qualified, base); ferr == nil && existing != nil {
			if mine, merr := ownCreate(ctx, inv, repo, existing, in); merr == nil && mine {
				return finishOwnCreate(ctx, inv, w, repo, existing, in)
			}
		}
	}
	return fmt.Errorf("pull request create failed: %w", err)
}

// createHead returns the head branch and the qualified head ref gh sends:
// --head (BRANCH or OWNER:BRANCH of the same repository), else the branch
// of the current mount.
func createHead(inv *Invocation, repo *Repo, head string) (branch, qualified string, err error) {
	if head != "" {
		parts := strings.Split(head, ":")
		switch {
		case len(parts) > 2:
			return "", "", fmt.Errorf("invalid qualified head ref format '%s'", head)
		case len(parts) == 2 && !strings.EqualFold(parts[0], repo.Owner):
			return "", "", Unsupportedf("--head %s names a branch in a fork; pull requests from forks are not supported in AgentFS. Push the branch to %s and pass --head BRANCH", head, repo.FullName())
		case len(parts) == 2:
			branch = parts[1]
		default:
			branch = head
		}
		if branch == "" || strings.HasPrefix(branch, "-") {
			return "", "", fmt.Errorf("invalid branch name: %q", branch)
		}
		return branch, head, nil
	}
	root, mount, ok := cwdMount(inv, repo)
	if !ok {
		return "", "", fmt.Errorf("could not determine the current branch: the current directory is not a mount of %s; pass --head BRANCH", repo.FullName())
	}
	if mount.Branch == "" {
		return "", "", fmt.Errorf("could not determine the current branch: the mount at %s is not on a branch; pass --head BRANCH", root)
	}
	return mount.Branch, mount.Branch, nil
}

// refuseUnpushed fails when a mount of repo on branch holds local commits
// that are not on GitHub yet: the pull request would not contain them.
func refuseUnpushed(inv *Invocation, repo *Repo, branch string) error {
	state := inv.Call.FS.State
	for _, m := range inv.forgeMounts() {
		if !strings.EqualFold(m.FullName(), repo.FullName()) || !strings.EqualFold(m.Host, repo.Host) || m.Mount.Branch != branch {
			continue
		}
		if n := len(state.Pending[m.MountRoot]); n > 0 {
			return fmt.Errorf("aborted: the mount at %s has %s on branch %q that GitHub does not have yet; run `git push` first",
				m.MountRoot, Pluralize(n, "unpushed local commit"), branch)
		}
	}
	return nil
}

// lineStart matches the start of every line, as gh's regexPattern does.
var lineStart = regexp.MustCompile(`(?m)^`)

// fillTitleBody computes gh's --fill defaults (initDefaultTitleBody) from
// commits, oldest first.
func fillTitleBody(branch string, commits []scm.Commit, first, verbose bool) (string, string) {
	if len(commits) == 1 || first {
		return splitCommitMessage(commits[0].Message)
	}
	var b strings.Builder
	for i, c := range commits {
		title, body := splitCommitMessage(c.Message)
		fmt.Fprintf(&b, "- **%s**\n", title)
		if verbose {
			b.WriteString(lineStart.ReplaceAllString(body, "  "))
			if i < len(commits)-1 {
				b.WriteString("\n\n")
			}
		}
	}
	return strings.Map(func(r rune) rune {
		if r == '_' || r == '-' {
			return ' '
		}
		return r
	}, branch), b.String()
}

// splitCommitMessage returns what git log's %s (the first paragraph on one
// line) and %b (the rest, newline-terminated) print for a commit message.
func splitCommitMessage(message string) (string, string) {
	message = strings.TrimLeft(strings.ReplaceAll(message, "\r\n", "\n"), "\n")
	subject, rest, _ := strings.Cut(message, "\n\n")
	lines := strings.Split(strings.TrimRight(subject, "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSpace(l)
	}
	body := strings.TrimRight(strings.TrimLeft(rest, "\n"), "\n")
	if body != "" {
		body += "\n"
	}
	return strings.Join(lines, " "), body
}

func renderCreateDryRun(w io.Writer, in scm.PullRequestCreate) error {
	var b strings.Builder
	b.WriteString("Would have created a Pull Request with:\n")
	fmt.Fprintf(&b, "title:\t%s\n", in.Title)
	fmt.Fprintf(&b, "draft:\t%t\n", in.Draft)
	fmt.Fprintf(&b, "base:\t%s\n", in.Base)
	fmt.Fprintf(&b, "head:\t%s\n", in.Head)
	for _, field := range []struct {
		name   string
		values []string
	}{{"labels", in.Labels}, {"reviewers", in.Reviewers}, {"assignees", in.Assignees}} {
		if len(field.values) > 0 {
			fmt.Fprintf(&b, "%s:\t%s\n", field.name, strings.Join(field.values, ", "))
		}
	}
	if in.Milestone != "" {
		fmt.Fprintf(&b, "milestones:\t%s\n", in.Milestone)
	}
	fmt.Fprintf(&b, "maintainerCanModify:\t%t\n", in.MaintainerCanModify)
	b.WriteString("body:\n")
	if in.Body != "" {
		b.WriteString(in.Body + "\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// openPullForHead finds the open pull request for head into base, as gh's
// finder does before creating.
func openPullForHead(ctx context.Context, w scm.PullRequestWriter, repo *Repo, branch, qualified, base string) (*scm.PullRequestTarget, error) {
	pulls, err := pullsForHead(ctx, w, repo, branch, qualified, base, []string{"OPEN"})
	if err != nil || len(pulls) == 0 {
		return nil, err
	}
	return pulls[0], nil
}

// pullsForHead lists the pull requests in states from head into base.
func pullsForHead(ctx context.Context, w scm.PullRequestWriter, repo *Repo, branch, qualified, base string, states []string) ([]*scm.PullRequestTarget, error) {
	list, err := w.PullRequestTargetsForHead(ctx, repo.FullName(), branch, states)
	if err != nil {
		return nil, err
	}
	sameRepo := !strings.Contains(qualified, ":") || strings.EqualFold(strings.SplitN(qualified, ":", 2)[0], repo.Owner)
	var out []*scm.PullRequestTarget
	for i := range list.PullRequests {
		pr := &list.PullRequests[i]
		if slices.Contains(states, pr.State) && pr.BaseRefName == base && pr.HeadRefName == branch && pr.IsCrossRepository != sameRepo {
			out = append(out, pr)
		}
	}
	return out, nil
}

// priorCreate finds the pull request an earlier attempt of this invocation
// created, in any state: a later command of the same script, such as gh pr
// merge or gh pr close, may already have merged or closed it, and GitHub
// would then accept a second pull request for the same head.
func priorCreate(ctx context.Context, inv *Invocation, w scm.PullRequestWriter, repo *Repo, branch, qualified, base string, in scm.PullRequestCreate) (*scm.PullRequestTarget, error) {
	if _, retry := inv.RetryWindow(ctx); !retry {
		return nil, nil
	}
	pulls, err := pullsForHead(ctx, w, repo, branch, qualified, base, []string{"OPEN", "CLOSED", "MERGED"})
	if err != nil {
		return nil, fmt.Errorf("error checking for existing pull request: %w", err)
	}
	var prior *scm.PullRequestTarget
	for _, pr := range pulls {
		mine, err := ownCreate(ctx, inv, repo, pr, in)
		if err != nil {
			return nil, err
		}
		if mine && (prior == nil || pr.CreatedAt.Before(prior.CreatedAt)) {
			prior = pr
		}
	}
	return prior, nil
}

// ownCreate reports whether existing is the pull request an earlier attempt
// of this invocation created: opened by the viewer inside the retry window
// with the same title and body.
func ownCreate(ctx context.Context, inv *Invocation, repo *Repo, existing *scm.PullRequestTarget, in scm.PullRequestCreate) (bool, error) {
	if !inv.InRetryWindow(ctx, existing.CreatedAt) || !SameText(existing.Title, in.Title) || !SameText(existing.Body, in.Body) {
		return false, nil
	}
	me, err := viewerLogin(ctx, repo)
	if err != nil {
		return false, err
	}
	return strings.EqualFold(existing.Author.Login, me), nil
}

// finishOwnCreate completes a pull request an earlier attempt created: it
// applies any metadata that attempt did not get to, then prints the URL.
func finishOwnCreate(ctx context.Context, inv *Invocation, w scm.PullRequestWriter, repo *Repo, pr *scm.PullRequestTarget, in scm.PullRequestCreate) error {
	edit := scm.PullRequestEdit{
		AddLabels:    missingFold(in.Labels, pr.Labels),
		AddAssignees: missingFold(in.Assignees, pr.Assignees),
		AddReviewers: missingFold(in.Reviewers, pr.ReviewRequests),
	}
	if in.Milestone != "" && !strings.EqualFold(in.Milestone, pr.Milestone) {
		edit.Milestone = &in.Milestone
	}
	if _, err := fmt.Fprintln(inv.Stdout, pr.URL); err != nil {
		return err
	}
	if len(edit.AddLabels)+len(edit.AddAssignees)+len(edit.AddReviewers) > 0 || edit.Milestone != nil {
		if err := w.EditPullRequest(ctx, repo.FullName(), pr.Ref(), edit); err != nil {
			return fmt.Errorf("pull request update failed: %w", err)
		}
	}
	return nil
}

// ---- gh pr edit ----

type prEditOptions struct {
	addAssignees, addLabels, addProjects, addReviewers    []string
	attach, removeAssignees, removeLabels, removeProjects []string
	removeReviewers                                       []string
	base, body, bodyFile, milestone, title                string
	removeMilestone                                       bool
}

func setupPREdit(f *FlagSet) Runner {
	o := &prEditOptions{}
	quoted(f.StringSlice(&o.addAssignees, "add-assignee", "", nil, "Add assigned users by their `login`. Use \"@me\" to assign yourself."))
	quoted(f.StringSlice(&o.addLabels, "add-label", "", nil, "Add labels by `name`"))
	quoted(f.StringSlice(&o.addProjects, "add-project", "", nil, "Add the pull request to projects by `title` (not supported in AgentFS)"))
	quoted(f.StringSlice(&o.addReviewers, "add-reviewer", "", nil, "Add or re-request reviewers by their `login`."))
	quoted(f.StringArray(&o.attach, "attach", "", nil, "Attach an image or video `file` (not supported in AgentFS)"))
	quoted(f.String(&o.base, "base", "B", "", "Change the base `branch` for this pull request"))
	f.String(&o.body, "body", "b", "", "Set the new body.")
	quoted(f.String(&o.bodyFile, "body-file", "F", "", "Read body text from `file` (use \"-\" to read from standard input)"))
	quoted(f.String(&o.milestone, "milestone", "m", "", "Edit the milestone the pull request belongs to by `name`"))
	quoted(f.StringSlice(&o.removeAssignees, "remove-assignee", "", nil, "Remove assigned users by their `login`. Use \"@me\" to unassign yourself."))
	quoted(f.StringSlice(&o.removeLabels, "remove-label", "", nil, "Remove labels by `name`"))
	f.Bool(&o.removeMilestone, "remove-milestone", "", false, "Remove the milestone association from the pull request")
	quoted(f.StringSlice(&o.removeProjects, "remove-project", "", nil, "Remove the pull request from projects by `title` (not supported in AgentFS)"))
	quoted(f.StringSlice(&o.removeReviewers, "remove-reviewer", "", nil, "Remove reviewers by their `login`."))
	f.String(&o.title, "title", "t", "", "Set the new title.")
	return func(ctx context.Context, inv *Invocation, args []string) error { return prEdit(ctx, inv, o, args) }
}

func prEdit(ctx context.Context, inv *Invocation, o *prEditOptions, args []string) error {
	changed := inv.Flags.Changed
	bodyEdited := changed("body") || o.bodyFile != ""
	if changed("body") && o.bodyFile != "" {
		return FlagErrorf("specify only one of `--body` or `--body-file`")
	}
	if o.bodyFile != "" {
		body, err := readBodyFile(ctx, inv, o.bodyFile)
		if err != nil {
			return err
		}
		o.body = body
	}
	if changed("milestone") && o.removeMilestone {
		return FlagErrorf("specify only one of `--milestone` or `--remove-milestone`")
	}
	dirty := changed("title") || bodyEdited || changed("base") || changed("add-reviewer") || changed("remove-reviewer") ||
		changed("add-assignee") || changed("remove-assignee") || changed("add-label") || changed("remove-label") ||
		changed("add-project") || changed("remove-project") || changed("milestone") || o.removeMilestone
	if !dirty && len(o.attach) == 0 {
		return PromptError("--title, --body, --reviewer, --assignee, --label, --project, or --milestone required when not running interactively")
	}
	switch {
	case len(o.attach) > 0:
		return Unsupportedf("--attach is not supported in AgentFS: uploading files is not available")
	case len(o.addProjects)+len(o.removeProjects) > 0:
		return Unsupportedf("--add-project and --remove-project are not supported in AgentFS")
	}
	repo, w, pr, err := findPull(ctx, inv, firstArg(args))
	if err != nil {
		return err
	}
	addAssignees, err := replaceSpecialLogins(ctx, repo, o.addAssignees)
	if err != nil {
		return err
	}
	removeAssignees, err := replaceSpecialLogins(ctx, repo, o.removeAssignees)
	if err != nil {
		return err
	}
	addReviewers, err := replaceSpecialLogins(ctx, repo, o.addReviewers)
	if err != nil {
		return err
	}
	removeReviewers, err := replaceSpecialLogins(ctx, repo, o.removeReviewers)
	if err != nil {
		return err
	}
	// Values that already hold are skipped, so a retry changes nothing the
	// first attempt already changed. Unknown names still reach the forge,
	// which reports them.
	edit := scm.PullRequestEdit{
		AddLabels: missingFold(o.addLabels, pr.Labels), RemoveLabels: presentFold(o.removeLabels, pr.Labels),
		AddAssignees: missingFold(addAssignees, pr.Assignees), RemoveAssignees: presentFold(removeAssignees, pr.Assignees),
		AddReviewers: missingFold(addReviewers, pr.ReviewRequests), RemoveReviewers: presentFold(removeReviewers, pr.ReviewRequests),
	}
	if changed("title") && o.title != pr.Title {
		edit.Title = &o.title
	}
	if bodyEdited && o.body != pr.Body {
		edit.Body = &o.body
	}
	if changed("base") && o.base != pr.BaseRefName {
		edit.Base = &o.base
	}
	if changed("milestone") && !strings.EqualFold(o.milestone, pr.Milestone) {
		edit.Milestone = &o.milestone
	} else if o.removeMilestone && pr.Milestone != "" {
		empty := ""
		edit.Milestone = &empty
	}
	if edit.Title != nil || edit.Body != nil || edit.Base != nil || edit.Milestone != nil ||
		len(edit.AddLabels)+len(edit.RemoveLabels)+len(edit.AddAssignees)+len(edit.RemoveAssignees)+
			len(edit.AddReviewers)+len(edit.RemoveReviewers) > 0 {
		if err := w.EditPullRequest(ctx, repo.FullName(), pr.Ref(), edit); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintln(inv.Stdout, pr.URL)
	return err
}

// ---- gh pr ready ----

func setupPRReady(f *FlagSet) Runner {
	var undo bool
	f.Bool(&undo, "undo", "", false, `Convert a pull request to "draft"`)
	return func(ctx context.Context, inv *Invocation, args []string) error {
		if err := repoFlagWithoutArgument(inv, args); err != nil {
			return err
		}
		repo, w, pr, err := findPull(ctx, inv, firstArg(args))
		if err != nil {
			return err
		}
		name := repo.FullName()
		if pr.State != "OPEN" {
			fmt.Fprintf(inv.Stderr, "X Pull request %s#%d is closed. Only draft pull requests can be marked as \"ready for review\"\n", name, pr.Number)
			return ErrSilent
		}
		if undo {
			if pr.IsDraft {
				_, err := fmt.Fprintf(inv.Stderr, "! Pull request %s#%d is already \"in draft\"\n", name, pr.Number)
				return err
			}
			if err := w.SetPullRequestDraft(ctx, name, pr.Ref(), true); err != nil {
				return fmt.Errorf("API call failed: %w", err)
			}
			_, err := fmt.Fprintf(inv.Stderr, "✓ Pull request %s#%d is converted to \"draft\"\n", name, pr.Number)
			return err
		}
		if !pr.IsDraft {
			_, err := fmt.Fprintf(inv.Stderr, "! Pull request %s#%d is already \"ready for review\"\n", name, pr.Number)
			return err
		}
		if err := w.SetPullRequestDraft(ctx, name, pr.Ref(), false); err != nil {
			return fmt.Errorf("API call failed: %w", err)
		}
		_, err = fmt.Fprintf(inv.Stderr, "✓ Pull request %s#%d is marked as \"ready for review\"\n", name, pr.Number)
		return err
	}
}

// ---- gh pr comment ----

func setupPRComment(f *FlagSet) Runner {
	var body, bodyFile string
	var attach []string
	var editLast, deleteLast, yes, createIfNone bool
	quoted(f.StringArray(&attach, "attach", "", nil, "Attach an image or video `file` (not supported in AgentFS)"))
	quoted(f.String(&body, "body", "b", "", "The comment body `text`"))
	quoted(f.String(&bodyFile, "body-file", "F", "", "Read body text from `file` (use \"-\" to read from standard input)"))
	f.Bool(&createIfNone, "create-if-none", "", false, "Create a new comment if no comments are found. Can be used only with --edit-last (not supported in AgentFS)")
	f.Bool(&deleteLast, "delete-last", "", false, "Delete the last comment of the current user (not supported in AgentFS)")
	f.Bool(&editLast, "edit-last", "", false, "Edit the last comment of the current user (not supported in AgentFS)")
	f.Bool(&yes, "yes", "", false, "Skip the delete confirmation prompt when --delete-last is provided")
	return func(ctx context.Context, inv *Invocation, args []string) error {
		if err := repoFlagWithoutArgument(inv, args); err != nil {
			return err
		}
		inputs := 0
		if inv.Flags.Changed("body") {
			inputs++
		}
		if inv.Flags.Changed("body-file") {
			inputs++
		}
		switch {
		case len(attach) > 0 && deleteLast:
			return FlagErrorf("`--attach` is not supported when using `--delete-last`")
		case createIfNone && !editLast:
			return FlagErrorf("`--create-if-none` can only be used with `--edit-last`")
		case yes && !deleteLast:
			return FlagErrorf("`--yes` should only be used with `--delete-last`")
		case deleteLast && inputs > 0:
			return FlagErrorf("should not provide comment body when using `--delete-last`")
		case deleteLast:
			return Unsupportedf("--delete-last is not supported in AgentFS: comments cannot be deleted")
		case inputs == 0 && len(attach) == 0:
			return PromptError("flags required when not running interactively")
		case inputs > 1:
			return FlagErrorf("specify only one of `--body`, `--body-file`, `--editor`, or `--web`")
		case len(attach) > 0:
			return Unsupportedf("--attach is not supported in AgentFS: uploading files is not available")
		case editLast:
			return Unsupportedf("--edit-last is not supported in AgentFS: comments cannot be edited")
		}
		if bodyFile != "" {
			text, err := readBodyFile(ctx, inv, bodyFile)
			if err != nil {
				return err
			}
			body = text
		}
		repo, _, pr, err := findPull(ctx, inv, firstArg(args))
		if err != nil {
			return err
		}
		comment, err := CreateCommentOnce(ctx, inv, repo, pr.Number, body)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(inv.Stdout, comment.URL)
		return err
	}
}

// ---- gh pr review ----

func setupPRReview(f *FlagSet) Runner {
	var approve, requestChanges, comment bool
	var body, bodyFile string
	f.Bool(&approve, "approve", "a", false, "Approve pull request")
	f.String(&body, "body", "b", "", "Specify the body of a review")
	quoted(f.String(&bodyFile, "body-file", "F", "", "Read body text from `file` (use \"-\" to read from standard input)"))
	f.Bool(&comment, "comment", "c", false, "Comment on a pull request")
	f.Bool(&requestChanges, "request-changes", "r", false, "Request changes on a pull request")
	return func(ctx context.Context, inv *Invocation, args []string) error {
		if err := repoFlagWithoutArgument(inv, args); err != nil {
			return err
		}
		if inv.Flags.Changed("body") && bodyFile != "" {
			return FlagErrorf("specify only one of `--body` or `--body-file`")
		}
		if bodyFile != "" {
			text, err := readBodyFile(ctx, inv, bodyFile)
			if err != nil {
				return err
			}
			body = text
		}
		var event string
		found := 0
		if approve {
			found++
			event = "APPROVE"
		}
		if requestChanges {
			found++
			event = "REQUEST_CHANGES"
			if body == "" {
				return FlagErrorf("body cannot be blank for request-changes review")
			}
		}
		if comment {
			found++
			event = "COMMENT"
			if body == "" {
				return FlagErrorf("body cannot be blank for comment review")
			}
		}
		switch {
		case found == 0 && body == "":
			return PromptError("--approve, --request-changes, or --comment required when not running interactively")
		case found == 0:
			return FlagErrorf("--body unsupported without --approve, --request-changes, or --comment")
		case found > 1:
			return FlagErrorf("need exactly one of --approve, --request-changes, or --comment")
		}
		repo, w, pr, err := findPull(ctx, inv, firstArg(args))
		if err != nil {
			return err
		}
		if prior, err := priorReview(ctx, inv, w, repo, pr, event, body); err != nil || prior {
			return err
		}
		if _, err := w.CreatePullRequestReview(ctx, repo.FullName(), pr.Ref(), scm.ReviewCreate{Event: event, Body: body}); err != nil {
			return fmt.Errorf("failed to create review: %w", err)
		}
		return nil
	}
}

// reviewStates maps review events to the state GitHub records.
var reviewStates = map[string]string{"APPROVE": "APPROVED", "REQUEST_CHANGES": "CHANGES_REQUESTED", "COMMENT": "COMMENTED"}

// priorReview reports whether an earlier attempt of this invocation already
// submitted the same review.
func priorReview(ctx context.Context, inv *Invocation, w scm.PullRequestWriter, repo *Repo, pr *scm.PullRequestTarget, event, body string) (bool, error) {
	if _, ok := inv.RetryWindow(ctx); !ok {
		return false, nil
	}
	me, err := viewerLogin(ctx, repo)
	if err != nil {
		return false, err
	}
	reviews, err := w.ListPullRequestReviews(ctx, repo.FullName(), pr.Ref())
	if err != nil {
		return false, err
	}
	var mine []scm.ReviewRecord
	for _, r := range reviews {
		if strings.EqualFold(r.Author, me) && r.State == reviewStates[event] && SameText(r.Body, body) {
			mine = append(mine, r)
		}
	}
	digest := Digest("review", repo.Host, repo.FullName(), strconv.Itoa(pr.Number), event, normalizeText(body))
	_, found := FindPrior(ctx, inv, digest, mine, func(r scm.ReviewRecord) time.Time { return r.SubmittedAt })
	return found, nil
}

// ---- gh pr merge ----

type prMergeOptions struct {
	authorEmail, body, bodyFile, matchHeadCommit, subject string
	admin, auto, deleteBranch, disableAuto                bool
	merge, rebase, squash                                 bool
}

func setupPRMerge(f *FlagSet) Runner {
	o := &prMergeOptions{}
	f.Bool(&o.admin, "admin", "", false, "Use administrator privileges to merge a pull request that does not meet requirements")
	quoted(f.String(&o.authorEmail, "author-email", "A", "", "Email `text` for merge commit author (not supported in AgentFS)"))
	f.Bool(&o.auto, "auto", "", false, "Automatically merge only after necessary requirements are met (not supported in AgentFS)")
	quoted(f.String(&o.body, "body", "b", "", "Body `text` for the merge commit"))
	quoted(f.String(&o.bodyFile, "body-file", "F", "", "Read body text from `file` (use \"-\" to read from standard input)"))
	f.Bool(&o.deleteBranch, "delete-branch", "d", false, "Delete the local and remote branch after merge")
	f.Bool(&o.disableAuto, "disable-auto", "", false, "Disable auto-merge for this pull request (not supported in AgentFS)")
	quoted(f.String(&o.matchHeadCommit, "match-head-commit", "", "", "Commit `SHA` that the pull request head must match to allow merge"))
	f.Bool(&o.merge, "merge", "m", false, "Merge the commits with the base branch")
	f.Bool(&o.rebase, "rebase", "r", false, "Rebase the commits onto the base branch")
	f.Bool(&o.squash, "squash", "s", false, "Squash the commits into one commit and merge it into the base branch")
	quoted(f.String(&o.subject, "subject", "t", "", "Subject `text` for the merge commit"))
	return func(ctx context.Context, inv *Invocation, args []string) error { return prMerge(ctx, inv, o, args) }
}

func prMerge(ctx context.Context, inv *Invocation, o *prMergeOptions, args []string) error {
	if err := repoFlagWithoutArgument(inv, args); err != nil {
		return err
	}
	method, methods := "", 0
	for _, m := range []struct {
		set  bool
		name string
	}{{o.merge, "merge"}, {o.rebase, "rebase"}, {o.squash, "squash"}} {
		if m.set {
			method = m.name
			methods++
		}
	}
	if methods > 1 {
		return FlagErrorf("only one of --merge, --rebase, or --squash can be enabled")
	}
	if countTrue(o.auto, o.disableAuto, o.admin) > 1 {
		return FlagErrorf("specify only one of `--auto`, `--disable-auto`, or `--admin`")
	}
	bodySet := inv.Flags.Changed("body") || o.bodyFile != ""
	if inv.Flags.Changed("body") && o.bodyFile != "" {
		return FlagErrorf("specify only one of `--body` or `--body-file`")
	}
	if o.bodyFile != "" {
		text, err := readBodyFile(ctx, inv, o.bodyFile)
		if err != nil {
			return err
		}
		o.body = text
	}
	switch {
	case o.auto || o.disableAuto:
		return Unsupportedf("--auto and --disable-auto are not supported in AgentFS: auto-merge is not available")
	case o.authorEmail != "":
		return Unsupportedf("--author-email is not supported in AgentFS")
	}
	if o.admin {
		if err := inv.Require("pr merge --admin", Gated); err != nil {
			return err
		}
	}
	if o.deleteBranch {
		if err := inv.Require("pr merge --delete-branch", Gated); err != nil {
			return err
		}
	}
	repo, w, pr, err := findPull(ctx, inv, firstArg(args))
	if err != nil {
		return err
	}
	name := repo.FullName()
	merged := pr.State == "MERGED"
	// A retry whose earlier attempt merged continues as that attempt would
	// have: no "already merged" warning, and the branch is still deleted.
	ownMerge := false
	if merged && pr.MergedAt != nil && inv.InRetryWindow(ctx, *pr.MergedAt) {
		me, err := viewerLogin(ctx, repo)
		if err != nil {
			return err
		}
		if strings.EqualFold(pr.MergedBy, me) {
			merged, ownMerge = false, true
		}
	}
	if !merged && !ownMerge {
		if reason := blockedReason(pr.MergeStateStatus, o.admin); reason != "" {
			fmt.Fprintf(inv.Stderr, "X Pull request %s#%d is not mergeable: %s.\n", name, pr.Number, reason)
			fmt.Fprintf(inv.Stderr, "To have the pull request merged after all the requirements have been met, add the `--auto` flag.\n")
			if !o.admin && (pr.MergeStateStatus == "BLOCKED" || pr.MergeStateStatus == "BEHIND") {
				fmt.Fprintf(inv.Stderr, "To use administrator privileges to immediately merge the pull request, add the `--admin` flag.\n")
			}
			return ErrSilent
		}
		if method == "" {
			return FlagErrorf("--merge, --rebase, or --squash required when not running interactively")
		}
		in := scm.PullRequestMerge{Method: method, Subject: o.subject, Body: o.body, BodySet: bodySet, ExpectedHeadOID: o.matchHeadCommit}
		if _, err := w.MergePullRequest(ctx, name, pr.Ref(), in); err != nil {
			return err
		}
	}
	if merged {
		fmt.Fprintf(inv.Stderr, "! Pull request %s#%d was already merged\n", name, pr.Number)
	}
	if !o.deleteBranch {
		return nil
	}
	if !inv.Flags.Changed("repo") {
		if _, mount, ok := cwdMount(inv, repo); ok && mount.Branch == pr.HeadRefName {
			if err := switchMountQuietly(ctx, inv, pr.BaseRefName); err != nil {
				return err
			}
		}
	}
	if merged || pr.IsCrossRepository {
		return nil
	}
	if err := w.DeleteBranch(ctx, name, pr.HeadRefName); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("failed to delete remote branch %s: %w", pr.HeadRefName, err)
	}
	return nil
}

func countTrue(values ...bool) int {
	n := 0
	for _, v := range values {
		if v {
			n++
		}
	}
	return n
}

// blockedReason is gh's explanation for a merge state that blocks merging.
func blockedReason(status string, admin bool) string {
	switch status {
	case "BLOCKED":
		if !admin {
			return "the base branch policy prohibits the merge"
		}
	case "BEHIND":
		if !admin {
			return "the head branch is not up to date with the base branch"
		}
	case "DIRTY":
		return "the merge commit cannot be cleanly created"
	}
	return ""
}

// ---- gh pr close and reopen ----

func setupPRClose(f *FlagSet) Runner {
	var comment string
	var deleteBranch bool
	f.String(&comment, "comment", "c", "", "Leave a closing comment")
	f.Bool(&deleteBranch, "delete-branch", "d", false, "Delete the local and remote branch after close")
	return func(ctx context.Context, inv *Invocation, args []string) error {
		if deleteBranch {
			if err := inv.Require("pr close --delete-branch", Gated); err != nil {
				return err
			}
		}
		repo, w, pr, err := findPull(ctx, inv, args[0])
		if err != nil {
			return err
		}
		name := repo.FullName()
		// A retry whose earlier attempt closed the pull request continues as
		// that attempt would have, deleting the branch if asked.
		ownClose := false
		if pr.State == "CLOSED" && pr.ClosedAt != nil && inv.InRetryWindow(ctx, *pr.ClosedAt) {
			me, err := viewerLogin(ctx, repo)
			if err != nil {
				return err
			}
			ownClose = strings.EqualFold(pr.ClosedBy, me)
		}
		switch {
		case pr.State == "MERGED":
			fmt.Fprintf(inv.Stderr, "X Pull request %s#%d (%s) can't be closed because it was already merged\n", name, pr.Number, pr.Title)
			return ErrSilent
		case pr.State != "OPEN" && !ownClose:
			_, err := fmt.Fprintf(inv.Stderr, "! Pull request %s#%d (%s) is already closed\n", name, pr.Number, pr.Title)
			return err
		}
		if !ownClose {
			if comment != "" {
				if _, err := CreateCommentOnce(ctx, inv, repo, pr.Number, comment); err != nil {
					return err
				}
			}
			if err := w.SetPullRequestState(ctx, name, pr.Ref(), "CLOSED"); err != nil {
				return fmt.Errorf("API call failed: %w", err)
			}
		}
		fmt.Fprintf(inv.Stderr, "✓ Closed pull request %s#%d (%s)\n", name, pr.Number, pr.Title)
		if !deleteBranch {
			return nil
		}
		switched := ""
		deleteLocal := !inv.Flags.Changed("repo")
		if deleteLocal {
			if _, mount, ok := cwdMount(inv, repo); !ok {
				fmt.Fprintf(inv.Stderr, "! Skipped deleting the local branch since current directory is not a git repository\n")
			} else if mount.Branch == pr.HeadRefName {
				info, err := repo.Forge.Repository(ctx, name, []string{"defaultBranchRef"})
				if err != nil {
					return err
				}
				if err := switchMountQuietly(ctx, inv, info.DefaultBranchRef.Name); err != nil {
					return err
				}
				switched = " and switched to branch " + info.DefaultBranchRef.Name
			}
		}
		if pr.IsCrossRepository {
			fmt.Fprintf(inv.Stderr, "! Skipped deleting the remote branch of a pull request from fork\n")
			if !deleteLocal {
				return nil
			}
		} else if err := w.DeleteBranch(ctx, name, pr.HeadRefName); err != nil {
			return fmt.Errorf("failed to delete remote branch %s: %w", pr.HeadRefName, err)
		}
		_, err = fmt.Fprintf(inv.Stderr, "✓ Deleted branch %s%s\n", pr.HeadRefName, switched)
		return err
	}
}

func setupPRReopen(f *FlagSet) Runner {
	var comment string
	f.String(&comment, "comment", "c", "", "Add a reopening comment")
	return func(ctx context.Context, inv *Invocation, args []string) error {
		repo, w, pr, err := findPull(ctx, inv, args[0])
		if err != nil {
			return err
		}
		name := repo.FullName()
		switch {
		case pr.State == "MERGED":
			fmt.Fprintf(inv.Stderr, "X Pull request %s#%d (%s) can't be reopened because it was already merged\n", name, pr.Number, pr.Title)
			return ErrSilent
		case pr.State == "OPEN":
			_, err := fmt.Fprintf(inv.Stderr, "! Pull request %s#%d (%s) is already open\n", name, pr.Number, pr.Title)
			return err
		}
		if comment != "" {
			if _, err := CreateCommentOnce(ctx, inv, repo, pr.Number, comment); err != nil {
				return err
			}
		}
		if err := w.SetPullRequestState(ctx, name, pr.Ref(), "OPEN"); err != nil {
			return fmt.Errorf("API call failed: %w", err)
		}
		_, err = fmt.Fprintf(inv.Stderr, "✓ Reopened pull request %s#%d (%s)\n", name, pr.Number, pr.Title)
		return err
	}
}

// ---- gh pr checkout ----

func setupPRCheckout(f *FlagSet) Runner {
	var branch, worktree string
	var detach, force, recurse bool
	quoted(f.String(&branch, "branch", "b", "", "Local branch name to use (not supported in AgentFS)"))
	f.Bool(&detach, "detach", "", false, "Checkout PR with a detached HEAD (not supported in AgentFS)")
	f.Bool(&force, "force", "f", false, "Reset the existing local branch to the latest state of the pull request (not supported in AgentFS)")
	f.Bool(&recurse, "recurse-submodules", "", false, "Update all submodules after checkout (not supported in AgentFS)")
	quoted(f.String(&worktree, "worktree", "", "", "Check out the pull request into a worktree at the given `path` (not supported in AgentFS)"))
	return func(ctx context.Context, inv *Invocation, args []string) error {
		if inv.Flags.Changed("worktree") && worktree == "" {
			return FlagErrorf("--worktree cannot be blank")
		}
		if len(args) == 0 {
			return FlagErrorf("pull request number, URL, or branch required when not running interactively")
		}
		for _, unsupported := range []struct {
			set  bool
			flag string
		}{{inv.Flags.Changed("branch"), "--branch"}, {detach, "--detach"}, {force, "--force"}, {recurse, "--recurse-submodules"}, {worktree != "", "--worktree"}} {
			if unsupported.set {
				return Unsupportedf("%s is not supported in AgentFS: gh pr checkout switches the current mount to the pull request's head branch", unsupported.flag)
			}
		}
		repo, _, pr, err := findPull(ctx, inv, args[0])
		if err != nil {
			return err
		}
		if pr.IsCrossRepository {
			head := pr.HeadRepository
			if head == "" {
				head = pr.HeadRepositoryOwner + "/<deleted>"
			}
			return Unsupportedf("pull request %s#%d comes from the fork %s; checking out pull requests from forks is not supported in AgentFS", repo.FullName(), pr.Number, head)
		}
		if strings.HasPrefix(pr.HeadRefName, "-") {
			return fmt.Errorf("invalid branch name: %q", pr.HeadRefName)
		}
		if _, _, ok := cwdMount(inv, repo); !ok {
			return fmt.Errorf("gh pr checkout switches the current directory's mount, which is not %s; cd into its mount first", repo.FullName())
		}
		_, mount, _ := cwdMount(inv, repo)
		if mount.Branch == pr.HeadRefName {
			// gh fast-forwards an existing local branch to the pull
			// request's head (git merge --ff-only), printing git's output.
			return shell.FastForwardBranch(ctx, inv.Call)
		}
		// gh runs git switch with its own streams: progress goes to
		// standard error and the tracking line to standard output.
		return shell.CheckoutBranch(ctx, inv.Call, pr.HeadRefName)
	}
}
