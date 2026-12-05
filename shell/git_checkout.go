package shell

import (
	"context"
	"errors"
)

// CheckoutBranch switches the Git mount containing the current directory to
// an existing remote branch, with the same preconditions and output as git
// checkout BRANCH: the index must be empty, no commits may be unpublished,
// and the working tree must be clean. Host-registered commands such as gh pr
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
	return r.checkout(ctx, branch)
}
