package gh

// Exit statuses and error presentation follow GitHub CLI v2.106.1 (MIT
// License, Copyright (c) 2019 GitHub Inc., github.com/cli/cli
// internal/ghcmd/cmd.go and pkg/cmdutil).

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Suhaibinator/AgentFS/scm"
)

// Exit statuses, as GitHub CLI uses them.
const (
	ExitOK      = 0
	ExitError   = 1
	ExitCancel  = 2
	ExitAuth    = 4
	ExitPending = 8
)

// FlagError is a usage error. gh prints it followed by the command's usage.
type FlagError struct{ err error }

func (e *FlagError) Error() string { return e.err.Error() }
func (e *FlagError) Unwrap() error { return e.err }

// FlagErrorf returns a usage error.
func FlagErrorf(format string, args ...any) error {
	return &FlagError{fmt.Errorf(format, args...)}
}

// FlagErrorWrap marks err as a usage error.
func FlagErrorWrap(err error) error { return &FlagError{err} }

var (
	// ErrSilent fails with exit status 1 without printing anything, after a
	// command has written its own diagnostics.
	ErrSilent = errors.New("SilentError")
	// ErrPending exits with status 8, as gh pr checks does while checks are
	// pending.
	ErrPending = errors.New("PendingError")
)

// NoResultsError reports an empty result. Like gh without a terminal, it
// prints nothing and exits 0.
type NoResultsError struct{ message string }

func (e NoResultsError) Error() string { return e.message }

// NewNoResultsError returns a NoResultsError with gh's message, such as
// "no pull requests match your search in OWNER/REPO".
func NewNoResultsError(message string) error { return NoResultsError{message} }

// AuthError exits with status 4.
type AuthError struct{ err error }

func (e *AuthError) Error() string { return e.err.Error() }
func (e *AuthError) Unwrap() error { return e.err }

// PolicyError reports an operation the host has not enabled.
type PolicyError struct {
	Operation string
	ReadOnly  bool
}

func (e *PolicyError) Error() string {
	if e.ReadOnly {
		return fmt.Sprintf("gh %s is not allowed: the host has made GitHub read-only for this session", e.Operation)
	}
	return fmt.Sprintf("gh %s is not allowed: the host has not enabled it for this session", e.Operation)
}

// UnsupportedError reports gh functionality AgentFS does not provide, such
// as browsers, editors, prompts, forks and unimplemented commands.
type UnsupportedError struct{ message string }

func (e *UnsupportedError) Error() string { return e.message }

// Unsupportedf returns an UnsupportedError.
func Unsupportedf(format string, args ...any) error {
	return &UnsupportedError{fmt.Sprintf(format, args...)}
}

// PromptError reports input gh would prompt for in a terminal. Messages
// match gh's non-interactive errors, for example "must provide `--title`
// and `--body` when not running interactively".
func PromptError(message string) error { return FlagErrorf("%s", message) }

// notImplemented is returned by registered commands whose group has not
// implemented them yet, and by providers lacking a capability.
func notImplemented(path string) error {
	return Unsupportedf("gh %s is not implemented yet in AgentFS", path)
}

// errorText adapts provider errors to gh's wording.
func errorText(err error) string {
	if errors.Is(err, scm.ErrNotImplemented) {
		return strings.TrimSuffix(err.Error(), ": "+scm.ErrNotImplemented.Error()) + " is not implemented yet by this provider"
	}
	return err.Error()
}

// finish prints err as gh does and returns the exit status.
func finish(ctx context.Context, stderr io.Writer, inv *Invocation, err error) int {
	if err == nil {
		return ExitOK
	}
	if ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		fmt.Fprintln(stderr, err)
		return ExitCancel
	}
	switch {
	case errors.Is(err, ErrSilent):
		return ExitError
	case errors.Is(err, ErrPending):
		return ExitPending
	}
	if _, ok := errors.AsType[NoResultsError](err); ok {
		return ExitOK
	}
	text := errorText(err)
	fmt.Fprintln(stderr, text)
	if _, ok := errors.AsType[*FlagError](err); ok || strings.HasPrefix(text, "unknown command ") {
		if !strings.HasSuffix(text, "\n") {
			fmt.Fprintln(stderr)
		}
		if inv != nil && inv.node != nil {
			fmt.Fprintln(stderr, usageString(inv.node))
		}
	}
	if _, ok := errors.AsType[*AuthError](err); ok {
		return ExitAuth
	}
	return ExitError
}
