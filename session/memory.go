package session

import (
	"bytes"
	"context"
	"errors"
	"sync"
)

// Memory stores heads and attachments in-process. Its zero value is ready to use.
// It must not be copied after first use.
type Memory struct {
	mu          sync.Mutex
	heads       map[uint64]*memoryHead
	attachments map[uint64]memoryAttachment
	lastID      uint64
}

type memoryHead struct {
	lock     chan struct{}
	owner    uint64
	current  uint64
	receipts map[string]memoryReceipt
}

type memoryReceipt struct {
	digest string
	result []byte
}

type memoryAttachment struct {
	scope Scope
	kind  string
	data  []byte
}

var (
	_ Heads       = (*Memory)(nil)
	_ Attachments = (*Memory)(nil)
)

func NewMemory() *Memory { return &Memory{} }

func (m *Memory) Apply(ctx context.Context, scope Scope, key, digest string, fn func(uint64) (uint64, []byte, error)) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	m.mu.Lock()
	if m.heads == nil {
		m.heads = make(map[uint64]*memoryHead)
	}
	head := m.heads[scope.SessionID]
	if head == nil {
		head = &memoryHead{lock: make(chan struct{}, 1)}
		m.heads[scope.SessionID] = head
	}
	m.mu.Unlock()

	select {
	case head.lock <- struct{}{}:
		defer func() { <-head.lock }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if head.receipts != nil && head.owner != scope.OwnerID {
		return nil, ErrOwnerMismatch
	}
	if receipt, ok := head.receipts[key]; ok {
		if receipt.digest != digest {
			return nil, ErrKeyReuse
		}
		return bytes.Clone(receipt.result), nil
	}

	next, result, err := fn(head.current)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if head.receipts == nil {
		head.owner = scope.OwnerID
		head.receipts = make(map[string]memoryReceipt)
	}
	head.current = next
	head.receipts[key] = memoryReceipt{digest: digest, result: bytes.Clone(result)}
	return result, nil
}

func (m *Memory) Put(ctx context.Context, scope Scope, kind string, data []byte) (uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if m.lastID == ^uint64(0) {
		return 0, errors.New("session attachment IDs exhausted")
	}
	if m.attachments == nil {
		m.attachments = make(map[uint64]memoryAttachment)
	}
	m.lastID++
	m.attachments[m.lastID] = memoryAttachment{scope: scope, kind: kind, data: bytes.Clone(data)}
	return m.lastID, nil
}

func (m *Memory) Get(ctx context.Context, scope Scope, kind string, id uint64, maxBytes int) ([]byte, error) {
	m.mu.Lock()
	attachment, ok := m.attachments[id]
	m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !ok || attachment.scope != scope || attachment.kind != kind {
		return nil, ErrAttachmentNotFound
	}
	if len(attachment.data) > maxBytes {
		return nil, ErrAttachmentTooLarge
	}
	return bytes.Clone(attachment.data), nil
}
