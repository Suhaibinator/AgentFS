// Package session defines the storage needed to persist AgentFS session state.
package session

import (
	"context"
	"errors"
)

const (
	StateKind  = "agentfs-state"
	OutputKind = "agentfs-output"
)

var (
	ErrOwnerMismatch      = errors.New("session owner mismatch")
	ErrKeyReuse           = errors.New("session request key already used with a different digest")
	ErrAttachmentNotFound = errors.New("session attachment not found")
	ErrAttachmentTooLarge = errors.New("session attachment exceeds size limit")
)

// Scope identifies a session and its authenticated owner. The host must verify
// the scope before calling a storage backend.
type Scope struct {
	SessionID uint64
	OwnerID   uint64
}

// Attachments stores immutable data and checks the scope and kind on every
// access. Get must reject attachments larger than maxBytes. A zero limit
// permits only empty attachments.
type Attachments interface {
	Put(ctx context.Context, scope Scope, kind string, data []byte) (uint64, error)
	Get(ctx context.Context, scope Scope, kind string, id uint64, maxBytes int) ([]byte, error)
}

// Heads serializes updates for one session. A new session starts with head 0.
// Apply atomically commits the new head and the result for the supplied key.
// Repeating a committed key with its original digest returns its stored result
// without invoking fn. Errors from fn leave the head and receipts unchanged.
// Callbacks may write immutable attachments before returning the next head.
type Heads interface {
	Apply(ctx context.Context, scope Scope, key, digest string, fn func(current uint64) (next uint64, result []byte, err error)) ([]byte, error)
}
