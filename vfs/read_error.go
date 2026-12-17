package vfs

import (
	"context"
	"errors"
	"io/fs"
	"syscall"
)

type readErrorKey struct{}

// WithReadErrorHandler sends the original failure of a provider read or
// search preparation to the host. The handler may receive sensitive
// operational details and must be safe for concurrent use. Virtual paths
// and shell diagnostics never need to include the underlying message.
func WithReadErrorHandler(ctx context.Context, handle func(error)) context.Context {
	return context.WithValue(ctx, readErrorKey{}, handle)
}

type providerReadError struct{ cause error }

func (e providerReadError) Unwrap() error { return e.cause }
func (e providerReadError) Error() string {
	switch {
	case errors.Is(e.cause, fs.ErrNotExist):
		return fs.ErrNotExist.Error()
	case errors.Is(e.cause, fs.ErrPermission):
		return fs.ErrPermission.Error()
	default:
		return syscall.EIO.Error()
	}
}

func readFailure(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if handle, _ := ctx.Value(readErrorKey{}).(func(error)); handle != nil {
		handle(err)
	}
	return providerReadError{err}
}
