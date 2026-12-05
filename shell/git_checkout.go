package shell

import (
	"bytes"
	"context"
	"errors"
	"strings"
)

// CheckoutBranch switches the Git mount containing the current directory to
// an existing remote branch, with the same preconditions and output as git
// switch BRANCH: the index must be empty, no commits may be unpublished, and
// the working tree must be clean. Unlike git checkout, it never detaches at a
// tag or commit of the same name. Host-registered commands such as gh pr
// checkout use it.
func CheckoutBranch(ctx context.Context, call *Call, branch string) error {
	root, mount, ok := call.FS.MountFor(call.FS.Abs("."))
	if !ok {
		return errors.New("not inside a Git mount")
	}
	r := gitRepo{call, root, mount, call.FS.Provider(mount.Provider)}
	if r.provider == nil {
		return errors.New("Git provider unavailable")
	}
	return r.checkout(ctx, "switch", []string{"--", branch})
}

// UncommittedChangeCount returns the number of entries git status
// --porcelain lists for the Git mount containing the current directory:
// staged and unstaged changes and untracked paths. gh pr create warns about
// them.
func UncommittedChangeCount(ctx context.Context, call *Call) (int, error) {
	root, mount, ok := call.FS.MountFor(call.FS.Abs("."))
	if !ok {
		return 0, errors.New("not inside a Git mount")
	}
	var out bytes.Buffer
	status := *call
	status.Stdout = &out
	r := gitRepo{&status, root, mount, call.FS.Provider(mount.Provider)}
	if r.provider == nil {
		return 0, errors.New("Git provider unavailable")
	}
	if err := r.status(ctx, "porcelain"); err != nil {
		return 0, err
	}
	return strings.Count(out.String(), "\n"), nil
}

// FastForwardBranch moves the Git mount containing the current directory,
// which must be clean and have no unpublished commits, to the current tip of
// its branch, printing git merge --ff-only's summary. gh pr checkout uses it
// when the mount is already on the pull request's branch.
func FastForwardBranch(ctx context.Context, call *Call) error {
	root, mount, ok := call.FS.MountFor(call.FS.Abs("."))
	if !ok {
		return errors.New("not inside a Git mount")
	}
	r := gitRepo{call, root, mount, call.FS.Provider(mount.Provider)}
	if r.provider == nil {
		return errors.New("Git provider unavailable")
	}
	return r.fastForward(ctx)
}
