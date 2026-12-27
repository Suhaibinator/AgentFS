package shell

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

type switchFixture struct {
	t          *testing.T
	ctx        context.Context
	fs         *vfs.FS
	provider   *scm.Memory
	base, tip  string
	failLog    bool
	failReadIn bool
	failTags   bool
}

// The fixture is on main at "Second commit". v1.0 and the branch other point
// to the initial commit, and v2.0 and a tag named other point to the tip.
func newSwitchFixture(t *testing.T) *switchFixture {
	t.Helper()
	ctx := context.Background()
	f := &switchFixture{t: t, ctx: ctx}
	var filesystem *vfs.FS
	filesystem, f.provider, f.base = gitFixture(t)
	tip, err := f.provider.Publish(ctx, "project", "main", f.base, []scm.Change{
		{Path: "file.txt", Data: []byte("second\n")}, {Path: "new/x", Data: []byte("x\n")},
	}, "Second commit\n\nBody")
	if err != nil {
		t.Fatal(err)
	}
	f.tip = tip
	for name, commit := range map[string]string{"v1.0": f.base, "v2.0": tip, "other": tip} {
		if err := f.provider.CreateTag("project", name, commit); err != nil {
			t.Fatal(err)
		}
	}
	state := filesystem.State
	mount := state.Mounts["/project"]
	mount.Commit = tip
	state.Mounts["/project"] = mount
	f.fs, err = vfs.Open(state, map[string]scm.Provider{"memory": failingProvider{f.provider, f}})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

type failingProvider struct {
	*scm.Memory
	f *switchFixture
}

func (p failingProvider) Log(ctx context.Context, repo, commit string, limit int) ([]scm.Commit, error) {
	if p.f.failLog {
		return nil, errors.New("log unavailable")
	}
	return p.Memory.Log(ctx, repo, commit, limit)
}

func (p failingProvider) Resolve(ctx context.Context, repo, ref string) (string, error) {
	if p.f.failTags && strings.HasPrefix(ref, "refs/tags/") {
		return "", errors.New("SCM API returned HTTP 403: rate limit exceeded")
	}
	return p.Memory.Resolve(ctx, repo, ref)
}

func (p failingProvider) ReadDir(ctx context.Context, repo, commit, dir string) ([]scm.Entry, error) {
	if p.f.failReadIn && dir != "" {
		return nil, errors.New("tree unavailable")
	}
	return p.Memory.ReadDir(ctx, repo, commit, dir)
}

func (f *switchFixture) git(args ...string) (stdout, stderr string, err error) {
	f.t.Helper()
	var out, diagnostics bytes.Buffer
	err = runGit(f.ctx, &Call{FS: f.fs, Args: args, Stdout: &out, Stderr: &diagnostics})
	if validation := f.fs.State.Validate(); validation != nil {
		f.t.Fatalf("git %q left invalid state: %v", args, validation)
	}
	return out.String(), diagnostics.String(), err
}

func (f *switchFixture) ok(args ...string) (stdout, stderr string) {
	f.t.Helper()
	stdout, stderr, err := f.git(args...)
	if err != nil {
		f.t.Fatalf("git %q: %v\n%s", args, err, stderr)
	}
	return stdout, stderr
}

func (f *switchFixture) mount() vfs.Mount { return f.fs.State.Mounts["/project"] }

func (f *switchFixture) expectHead(label string, want vfs.Mount) {
	f.t.Helper()
	if got := f.mount(); got != want {
		f.t.Fatalf("%s: mount = %+v, want %+v", label, got, want)
	}
}

func TestGitCheckoutDetachesAndReturns(t *testing.T) {
	f := newSwitchFixture(t)
	base, tip := gitAbbrev(f.base), gitAbbrev(f.tip)
	onMain := f.mount()
	detached := func(commit, label string) vfs.Mount {
		m := onMain
		m.Branch, m.Commit, m.DetachedAt = "", commit, label
		return m
	}
	const tracking = "Your branch is up to date with 'origin/main'.\n"

	stdout, stderr := f.ok("checkout", "v1.0")
	if want := "Note: switching to 'v1.0'.\n" + gitDetachedAdvice + "HEAD is now at " + base + " Initial commit\n"; stdout != "" || stderr != want {
		t.Fatalf("checkout v1.0: stdout %q stderr %q, want %q", stdout, stderr, want)
	}
	f.expectHead("checkout v1.0", detached(f.base, "v1.0"))
	if got, _ := f.ok("status"); got != "HEAD detached at v1.0\nnothing to commit, working tree clean\n" {
		t.Errorf("status = %q", got)
	}
	if got, _ := f.ok("branch"); got != "* (HEAD detached at v1.0)\n  main\n  other\n" {
		t.Errorf("branch = %q", got)
	}
	if got, _ := f.ok("show", "HEAD:file.txt"); got != "base\n" {
		t.Errorf("detached file = %q", got)
	}

	_, stderr = f.ok("checkout", "v2.0")
	if want := "Previous HEAD position was " + base + " Initial commit\nHEAD is now at " + tip + " Second commit\n"; stderr != want {
		t.Errorf("checkout v2.0 stderr = %q, want %q", stderr, want)
	}
	f.expectHead("checkout v2.0", detached(f.tip, "v2.0"))

	// Detaching again at the same commit keeps git's label.
	_, stderr = f.ok("checkout", "--detach")
	if want := "HEAD is now at " + tip + " Second commit\n"; stderr != want {
		t.Errorf("checkout --detach stderr = %q", stderr)
	}
	f.expectHead("checkout --detach", detached(f.tip, "v2.0"))
	f.ok("checkout", f.base)
	f.expectHead("full commit ID", detached(f.base, ""))
	f.ok("switch", "--detach", "refs/tags/v1.0")
	f.expectHead("same commit through a tag", detached(f.base, ""))

	stdout, stderr = f.ok("checkout", "main")
	if want := "Previous HEAD position was " + base + " Initial commit\nSwitched to branch 'main'\n"; stdout != tracking || stderr != want {
		t.Errorf("checkout main: stdout %q stderr %q", stdout, stderr)
	}
	f.expectHead("checkout main", onMain)
	stdout, stderr = f.ok("switch", "main")
	if stdout != tracking || stderr != "Already on 'main'\n" {
		t.Errorf("switch main: stdout %q stderr %q", stdout, stderr)
	}
	stdout, stderr = f.ok("checkout", "HEAD")
	if stdout != tracking || stderr != "" {
		t.Errorf("checkout HEAD: stdout %q stderr %q", stdout, stderr)
	}

	_, stderr = f.ok("checkout", "--detach", "main")
	if want := "HEAD is now at " + tip + " Second commit\n"; stderr != want {
		t.Errorf("checkout --detach main stderr = %q", stderr)
	}
	f.expectHead("checkout --detach main", detached(f.tip, "refs/heads/main"))
	if got, _ := f.ok("status"); !strings.HasPrefix(got, "HEAD detached at refs/heads/main\n") {
		t.Errorf("status = %q", got)
	}
	// Returning to the branch at the same commit has no previous position.
	if _, stderr = f.ok("switch", "main"); stderr != "Switched to branch 'main'\n" {
		t.Errorf("switch main stderr = %q", stderr)
	}

	stdout, stderr = f.ok("checkout", "-q", "v1.0")
	if stdout != "" || stderr != "" {
		t.Errorf("quiet checkout printed %q %q", stdout, stderr)
	}
	stdout, stderr = f.ok("checkout", "--quiet", "main")
	if stdout != "" || stderr != "" {
		t.Errorf("quiet checkout printed %q %q", stdout, stderr)
	}
	f.expectHead("quiet return", onMain)
}

func TestGitCheckoutResolvesRefs(t *testing.T) {
	f := newSwitchFixture(t)
	onMain := f.mount()
	for _, tc := range []struct {
		args           []string
		commit, branch string
		label          string
		note           bool
	}{
		{[]string{"checkout", "tags/v1.0"}, f.base, "", "v1.0", true},
		{[]string{"checkout", "refs/tags/v2.0"}, f.tip, "", "v2.0", true},
		{[]string{"checkout", "refs/heads/main"}, f.tip, "", "refs/heads/main", true},
		{[]string{"checkout", "heads/other"}, f.base, "", "refs/heads/other", true},
		{[]string{"checkout", strings.ToUpper(f.base)}, f.base, "", "", true},
		{[]string{"checkout", f.base[:4]}, f.base, "", "", true},
		{[]string{"checkout", strings.ToUpper(f.tip[:7])}, f.tip, "", "", true},
		{[]string{"checkout", "--detach", "v1.0"}, f.base, "", "v1.0", false},
		// A name that is both a branch and a tag is ambiguous, so git shows
		// the commit rather than the ref.
		{[]string{"checkout", "-d", "other"}, f.base, "", "", false},
		{[]string{"checkout", "-d", "heads/other"}, f.base, "", "refs/heads/other", false},
		{[]string{"checkout", "v1.0", "--"}, f.base, "", "v1.0", true},
		{[]string{"switch", "--detach"}, f.tip, "", "", false},
		{[]string{"switch", "-d", f.base}, f.base, "", "", false},
		// The branch wins over the tag with the same name.
		{[]string{"checkout", "other"}, f.base, "other", "", false},
		{[]string{"switch", "other"}, f.base, "other", "", false},
		{[]string{"switch", "--", "other"}, f.base, "other", "", false},
	} {
		f.fs.State.Mounts["/project"] = onMain
		stdout, stderr, err := f.git(tc.args...)
		if err != nil {
			t.Errorf("git %q: %v %s", tc.args, err, stderr)
			continue
		}
		want := onMain
		want.Commit, want.Branch, want.DetachedAt = tc.commit, tc.branch, tc.label
		if got := f.mount(); got != want {
			t.Errorf("git %q: mount %+v, want %+v", tc.args, got, want)
		}
		if note := strings.HasPrefix(stderr, "Note: switching to '"+tc.args[len(tc.args)-1]); note != tc.note && tc.args[len(tc.args)-1] != "--" {
			t.Errorf("git %q: stderr %q", tc.args, stderr)
		}
		if tc.branch != "" && (stdout == "" || !strings.HasSuffix(stderr, "Switched to branch '"+tc.branch+"'\n")) {
			t.Errorf("git %q: stdout %q stderr %q", tc.args, stdout, stderr)
		}
	}
}

func TestGitCheckoutErrors(t *testing.T) {
	f := newSwitchFixture(t)
	onMain := f.mount()
	for _, tc := range []struct {
		args   []string
		status int
		stderr string
		err    string
	}{
		{[]string{"checkout", "nosuch"}, 1, "error: pathspec 'nosuch' did not match any file(s) known to git. Use git branch --list or git tag -l to find a ref\n", ""},
		{[]string{"checkout", f.base[:3]}, 1, "error: pathspec '" + f.base[:3] + "' did not match any file(s) known to git. Use git branch --list or git tag -l to find a ref\n", ""},
		{[]string{"checkout", "tags/nosuch"}, 1, "error: pathspec 'tags/nosuch'", ""},
		{[]string{"checkout", "--detach", "nosuch"}, 128, "fatal: git checkout: --detach does not take a path argument 'nosuch'\n", ""},
		{[]string{"checkout", "nosuch", "--"}, 128, "fatal: invalid reference: nosuch\n", ""},
		{[]string{"switch", "nosuch"}, 128, "fatal: invalid reference: nosuch\n", ""},
		{[]string{"switch", "--detach", "nosuch"}, 128, "fatal: invalid reference: nosuch\n", ""},
		{[]string{"switch"}, 128, "fatal: missing branch or commit argument\n", ""},
		{[]string{"switch", "-q"}, 128, "fatal: missing branch or commit argument\n", ""},
		{[]string{"switch", "v1.0"}, 128, "fatal: a branch is expected, got tag 'v1.0'\nhint: If you want to detach HEAD at the commit, try again with the --detach option.\n", ""},
		{[]string{"switch", "tags/v1.0"}, 128, "fatal: a branch is expected, got tag 'v1.0'\n", ""},
		{[]string{"switch", "refs/tags/v2.0"}, 128, "fatal: a branch is expected, got tag 'v2.0'\n", ""},
		{[]string{"checkout", ""}, 128, gitEmptyPathspec, ""},
		{[]string{"checkout", "--detach", ""}, 128, gitEmptyPathspec, ""},
		{[]string{"checkout", "", "--"}, 128, "fatal: invalid reference: \n", ""},
		{[]string{"switch", ""}, 128, "fatal: invalid reference: \n", ""},
		{[]string{"switch", "--detach", ""}, 128, "fatal: invalid reference: \n", ""},
		{[]string{"checkout", "untracked"}, 1, "error: pathspec 'untracked' did not match any file(s) known to git.", ""},
		{[]string{"checkout", "file.txt"}, 0, "", `unsupported git checkout path "file.txt": this workspace cannot restore files with git checkout. Use git show HEAD:file.txt > file.txt to discard edits`},
		{[]string{"checkout", "dir"}, 0, "", `unsupported git checkout path "dir"`},
		{[]string{"switch", f.base[:7]}, 128, "fatal: a branch is expected, got commit '" + f.base[:7] + "'\n", ""},
		{[]string{"switch", "heads/main"}, 128, "fatal: a branch is expected, got 'refs/heads/main'\n", ""},
		{[]string{"switch", "HEAD"}, 128, "fatal: a branch is expected, got 'refs/heads/main'\n", ""},
		{[]string{"checkout", "HEAD~1"}, 0, "", `unsupported git checkout revision "HEAD~1". Use git log -n 5 to find a commit ID, then git checkout <commit>`},
		{[]string{"switch", "--detach", "v1.0^"}, 0, "", `unsupported git switch revision "v1.0^". Use git log -n 5 to find a commit ID, then git switch --detach <commit>`},
		{[]string{"checkout", "-"}, 0, "", `unsupported git checkout revision "-"`},
		{[]string{"checkout", "@"}, 0, "", `unsupported git checkout revision "@"`},
		{[]string{"checkout", "main@{1}"}, 0, "", `unsupported git checkout revision "main@{1}"`},
		{[]string{"checkout", "origin/main"}, 0, "", `unsupported git checkout revision "origin/main". The workspace reads branches from the remote, so use git checkout --detach main`},
		{[]string{"checkout", "refs/remotes/origin/other"}, 0, "", `use git checkout --detach other`},
		{[]string{"switch", "remotes/upstream/x"}, 0, "", `use git switch --detach <branch>`},
		{[]string{"checkout", "-b", "topic"}, 0, "", `unsupported git checkout arguments`},
		{[]string{"checkout", "main", "file.txt"}, 0, "", `unsupported git checkout arguments`},
		{[]string{"checkout", "--", "file.txt"}, 0, "", `unsupported git checkout arguments`},
		{[]string{"switch", "-c", "topic"}, 0, "", `unsupported git switch arguments`},
		{[]string{"switch", "main", "other"}, 0, "", `unsupported git switch arguments`},
		{[]string{"switch", "--", "main", "other"}, 0, "", `unsupported git switch arguments`},
	} {
		stdout, stderr, err := f.git(tc.args...)
		switch {
		case tc.status != 0:
			if err != Exit(tc.status) || !strings.HasPrefix(stderr, tc.stderr) || stdout != "" {
				t.Errorf("git %q: error %v, stdout %q, stderr %q; want status %d and %q", tc.args, err, stdout, stderr, tc.status, tc.stderr)
			}
		case err == nil || !strings.Contains(err.Error(), tc.err) || stdout != "" || stderr != "":
			t.Errorf("git %q: error %v, stdout %q, stderr %q; want %q", tc.args, err, stdout, stderr, tc.err)
		}
		if f.mount() != onMain {
			t.Fatalf("git %q changed the mount to %+v", tc.args, f.mount())
		}
	}
}

const gitEmptyPathspec = "fatal: empty string is not a valid pathspec. please use . instead if you meant to match all paths\n"

// An empty ref is never the current branch, even when HEAD is detached and
// the mount has no branch.
func TestGitCheckoutEmptyRefWhileDetached(t *testing.T) {
	f := newSwitchFixture(t)
	f.ok("checkout", "v1.0")
	detached := f.mount()
	for _, tc := range []struct {
		args   []string
		stderr string
	}{
		{[]string{"checkout", ""}, gitEmptyPathspec},
		{[]string{"checkout", "--detach", ""}, gitEmptyPathspec},
		{[]string{"checkout", "-q", ""}, gitEmptyPathspec},
		{[]string{"checkout", "", "--"}, "fatal: invalid reference: \n"},
		{[]string{"switch", ""}, "fatal: invalid reference: \n"},
		{[]string{"switch", "--detach", ""}, "fatal: invalid reference: \n"},
	} {
		stdout, stderr, err := f.git(tc.args...)
		if err != Exit(128) || stdout != "" || stderr != tc.stderr {
			t.Errorf("git %q: error %v, stdout %q, stderr %q; want %q", tc.args, err, stdout, stderr, tc.stderr)
		}
		f.expectHead(strings.Join(tc.args, " "), detached)
	}
}

// Git warns about a name that is both a branch and a tag, checks out the
// branch, and labels a detached HEAD there with the commit.
func TestGitCheckoutAmbiguousRef(t *testing.T) {
	f := newSwitchFixture(t)
	onMain := f.mount()
	const warning = "warning: refname 'other' is ambiguous.\n"
	_, stderr := f.ok("checkout", "other")
	if !strings.HasPrefix(stderr, warning+"Switched to branch 'other'\n") {
		t.Errorf("checkout other stderr = %q", stderr)
	}
	if got := f.mount(); got.Branch != "other" || got.Commit != f.base {
		t.Errorf("checkout other: mount %+v", got)
	}
	f.ok("checkout", "main")
	if stdout, stderr := f.ok("checkout", "-q", "other"); stdout != "" || stderr != warning {
		t.Errorf("quiet checkout other: stdout %q stderr %q", stdout, stderr)
	}
	f.ok("checkout", "main")
	_, stderr = f.ok("switch", "--detach", "other")
	if want := warning + "HEAD is now at " + gitAbbrev(f.base) + " Initial commit\n"; stderr != want {
		t.Errorf("switch --detach other stderr = %q, want %q", stderr, want)
	}
	want := onMain
	want.Branch, want.Commit = "", f.base
	f.expectHead("ambiguous detach", want)
	if got, _ := f.ok("status"); !strings.HasPrefix(got, "HEAD detached at "+gitAbbrev(f.base)+"\n") {
		t.Errorf("status = %q", got)
	}
	if _, stderr := f.ok("checkout", "main"); strings.Contains(stderr, "warning") {
		t.Errorf("checkout main stderr = %q", stderr)
	}
	if _, stderr := f.ok("checkout", "heads/other"); strings.Contains(stderr, "warning") {
		t.Errorf("checkout heads/other stderr = %q", stderr)
	}
}

// A tag whose name starts with origin/ is checked out like any other tag.
func TestGitCheckoutTagNamedLikeRemoteBranch(t *testing.T) {
	f := newSwitchFixture(t)
	if err := f.provider.CreateTag("project", "origin/t", f.base); err != nil {
		t.Fatal(err)
	}
	onMain := f.mount()
	f.ok("checkout", "origin/t")
	want := onMain
	want.Branch, want.Commit, want.DetachedAt = "", f.base, "origin/t"
	f.expectHead("checkout origin/t", want)
	f.ok("checkout", "main")
	if _, _, err := f.git("checkout", "origin/main"); err == nil || !strings.Contains(err.Error(), "use git checkout --detach main") {
		t.Fatalf("checkout origin/main: %v", err)
	}
}

// A branch name that cannot be recorded as a detached HEAD label is refused
// with an ordinary error before anything changes.
func TestGitCheckoutRefusesUnrecordableLabels(t *testing.T) {
	f := newSwitchFixture(t)
	onMain := f.mount()
	for _, name := range []string{strings.Repeat("b", 1100), "a b", "a\x1bb", "c\u0085d"} {
		if err := f.provider.CreateBranch("project", name, f.base); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"checkout", "--detach", name}, {"switch", "-d", "refs/heads/" + name}} {
			stdout, stderr, err := f.git(args...)
			var exit exitError
			if err == nil || errors.As(err, &exit) || !strings.Contains(err.Error(), "cannot record") || stdout != "" || stderr != "" {
				t.Errorf("git %q: error %v, stdout %q, stderr %q", args, err, stdout, stderr)
			}
			f.expectHead("unrecordable label", onMain)
		}
	}
	// Every valid tag name fits the label.
	long := strings.Repeat("t", scm.MaxTagName)
	if err := f.provider.CreateTag("project", long, f.base); err != nil {
		t.Fatal(err)
	}
	f.ok("checkout", "-q", long)
	want := onMain
	want.Branch, want.Commit, want.DetachedAt = "", f.base, long
	f.expectHead("longest tag", want)
}

func TestGitCheckoutGuardsAndAtomicity(t *testing.T) {
	f := newSwitchFixture(t)
	onMain := f.mount()
	f.failLog = true
	if _, _, err := f.git("checkout", "v1.0"); err == nil || !strings.Contains(err.Error(), "log unavailable") {
		t.Fatalf("checkout with failing Log: %v", err)
	}
	f.expectHead("failed Log", onMain)
	// Quiet checkout needs no commit subjects.
	f.ok("checkout", "-q", "v1.0")
	f.ok("checkout", "-q", "main")
	f.failLog = false

	if err := f.fs.Chdir(f.ctx, "/project/dir"); err != nil {
		t.Fatal(err)
	}
	f.failReadIn = true
	if _, _, err := f.git("checkout", "v1.0"); err == nil || !strings.Contains(err.Error(), "tree unavailable") {
		t.Fatalf("checkout with failing ReadDir: %v", err)
	}
	f.expectHead("failed ReadDir", onMain)
	f.failReadIn = false
	if err := f.fs.Chdir(f.ctx, "/project/new"); err != nil {
		t.Fatal(err)
	}
	call := &Call{FS: f.fs, Stdout: io.Discard, Stderr: io.Discard}
	if err := CheckoutBranch(f.ctx, call, "other"); err == nil || !strings.Contains(err.Error(), "does not contain the current directory /project/new") {
		t.Fatalf("host checkout without the current directory: %v", err)
	}
	f.expectHead("missing directory", onMain)
	f.failLog = true
	if _, _, err := f.git("checkout", "v1.0"); err == nil || !strings.Contains(err.Error(), "log unavailable") {
		t.Fatalf("checkout with failing feedback: %v", err)
	}
	f.failLog = false
	f.expectHead("failed feedback", onMain)
	if _, ok := f.fs.State.Overlay["/project/new"]; ok {
		t.Fatal("failed checkout created a private directory")
	}
	if err := f.fs.Chdir(f.ctx, "/project"); err != nil {
		t.Fatal(err)
	}

	f.ok("checkout", "v1.0")
	detached := f.mount()
	if err := f.fs.WriteFile(f.ctx, "file.txt", []byte("edited\n")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.git("checkout", "main"); err == nil || !strings.Contains(err.Error(), "checkout would overwrite local changes: file.txt") {
		t.Fatalf("dirty checkout: %v", err)
	}
	f.ok("add", "file.txt")
	if _, _, err := f.git("switch", "main"); err == nil || !strings.Contains(err.Error(), "checkout requires an empty index and no unpublished commits") {
		t.Fatalf("staged checkout: %v", err)
	}
	f.expectHead("refused switch", detached)
	// Staging, status and diff keep working, but a detached HEAD cannot commit.
	if got, _ := f.ok("status", "--short"); got != "M  file.txt\n" {
		t.Errorf("status = %q", got)
	}
	_, _, err := f.git("commit", "-m", "detached")
	if want := "cannot commit: HEAD is detached at v1.0 and this workspace cannot create a branch to hold the commit. Switch to a branch first with git switch <branch>"; err == nil || err.Error() != want {
		t.Fatalf("detached commit: %v", err)
	}
	if len(f.fs.State.Pending["/project"]) != 0 {
		t.Fatal("detached commit saved a pending commit")
	}
	if _, _, err := f.git("push"); err == nil || err.Error() != "cannot push a detached HEAD. Switch to a branch with git switch <branch>" {
		t.Fatalf("detached push: %v", err)
	}
	// Checking out the same commit changes nothing, so it keeps local changes.
	if _, stderr := f.ok("checkout", "v1.0"); stderr != "HEAD is now at "+gitAbbrev(f.base)+" Initial commit\n" {
		t.Errorf("same-commit checkout stderr = %q", stderr)
	}
	if len(f.fs.State.Index) != 1 {
		t.Fatal("same-commit checkout dropped the index")
	}
}

func TestGitCheckoutClearsWorkspaceEdits(t *testing.T) {
	f := newSwitchFixture(t)
	f.ok("checkout", "v1.0")
	if _, err := f.fs.Stat(f.ctx, "new"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("detached tree contains a later directory: %v", err)
	}
	f.ok("checkout", "main")
	if data, err := f.fs.ReadFile(f.ctx, "new/x"); err != nil || string(data) != "x\n" {
		t.Fatalf("branch file = %q, %v", data, err)
	}
}

// The same-name tag lookup only feeds the ambiguity warning, so its failure
// must not block switching to a branch that resolved.
func TestGitCheckoutBranchIgnoresTagLookupFailure(t *testing.T) {
	f := newSwitchFixture(t)
	onMain := f.mount()
	f.ok("checkout", "-q", "v1.0")
	f.failTags = true
	f.ok("checkout", "main")
	f.expectHead("branch after failed tag lookup", onMain)
	f.ok("switch", "main")
	if _, stderr, err := f.git("checkout", "v2.0"); err == nil {
		t.Fatalf("tag checkout with failing tag lookup succeeded: %s", stderr)
	}
	f.expectHead("failed tag checkout", onMain)
}
