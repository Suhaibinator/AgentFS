package session

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
)

// Content types hosts should allow when registering the StateKind and
// OutputKind private object types. A state attachment is a Zstandard-compressed
// protobuf message (see vfs.EncodeState). An output attachment is JSON.
const (
	StateContentType  = "application/zstd"
	OutputContentType = "application/json"
)

// ErrInvalidPrivateAttachment indicates that an attachment failed a scope,
// integrity, size, or visibility check.
var ErrInvalidPrivateAttachment = errors.New("invalid private session attachment")

// PrivateAttachmentInput describes an immutable server-produced object.
type PrivateAttachmentInput struct {
	UserID      uint64
	ObjectType  string
	EntityID    string
	Filename    string
	ContentType string
	Data        []byte
}

// PrivateAttachmentMetadata describes a persisted object's identity and
// integrity. ContentSHA256 is the lowercase hex digest of the raw bytes.
type PrivateAttachmentMetadata struct {
	AttachmentID  uint64
	OwnerUserID   uint64
	ObjectType    string
	EntityID      string
	Filename      string
	ContentType   string
	ContentSHA256 string
	SizeBytes     uint64
	InternalOnly  bool
	Vetted        bool
}

// PrivateAttachments adapts a host's server-only blob API to Attachments.
type PrivateAttachments struct {
	store  func(context.Context, PrivateAttachmentInput) (PrivateAttachmentMetadata, error)
	lookup func(context.Context, uint64) (PrivateAttachmentMetadata, error)
	read   func(context.Context, uint64, uint64) ([]byte, PrivateAttachmentMetadata, error)
}

var _ Attachments = (*PrivateAttachments)(nil)

// NewPrivateAttachments connects the host's private attachment operations.
// Store must reuse a vetted object when the same object type and entity have
// identical immutable metadata and bytes. Lookup returns trusted metadata
// without reading the body and should return ErrAttachmentNotFound for a missing
// ID. Read accepts an attachment ID and byte ceiling and must enforce that
// ceiling before and during the read. The host registers StateKind and OutputKind
// as server-only attachment types and keeps published metadata immutable.
func NewPrivateAttachments(
	store func(context.Context, PrivateAttachmentInput) (PrivateAttachmentMetadata, error),
	lookup func(context.Context, uint64) (PrivateAttachmentMetadata, error),
	read func(context.Context, uint64, uint64) ([]byte, PrivateAttachmentMetadata, error),
) (*PrivateAttachments, error) {
	if store == nil || lookup == nil || read == nil {
		return nil, errors.New("private attachments require store, lookup, and read operations")
	}
	return &PrivateAttachments{store: store, lookup: lookup, read: read}, nil
}

// Put stores content in the owner's session and returns its attachment ID.
func (a *PrivateAttachments) Put(ctx context.Context, scope Scope, kind string, data []byte) (uint64, error) {
	if !validAttachmentScope(scope, kind) || len(data) == 0 {
		return 0, ErrInvalidPrivateAttachment
	}
	digest := attachmentDigest(data)
	meta, err := a.store(ctx, PrivateAttachmentInput{
		UserID:      scope.OwnerID,
		ObjectType:  kind,
		EntityID:    attachmentEntity(scope, digest),
		Filename:    attachmentFilename(kind),
		ContentType: attachmentContentType(kind),
		Data:        data,
	})
	if err != nil {
		return 0, fmt.Errorf("store private session attachment: %w", err)
	}
	if !matchesAttachment(meta, scope, kind) || meta.ContentSHA256 != digest || meta.SizeBytes != uint64(len(data)) {
		return 0, ErrInvalidPrivateAttachment
	}
	return meta.AttachmentID, nil
}

// Get checks the attachment's scope and size before reading any bytes and
// verifies the body against the same metadata after reading. Scope or kind
// mismatches in the lookup metadata return ErrAttachmentNotFound.
func (a *PrivateAttachments) Get(ctx context.Context, scope Scope, kind string, id uint64, maxBytes int) ([]byte, error) {
	if !validAttachmentScope(scope, kind) || id == 0 || maxBytes < 0 {
		return nil, ErrInvalidPrivateAttachment
	}
	meta, err := a.lookup(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("look up private session attachment: %w", err)
	}
	if meta.AttachmentID != id || !matchesAttachment(meta, scope, kind) {
		return nil, ErrAttachmentNotFound
	}
	if meta.SizeBytes > uint64(maxBytes) {
		return nil, ErrAttachmentTooLarge
	}
	data, readMeta, err := a.read(ctx, id, meta.SizeBytes)
	if err != nil {
		return nil, fmt.Errorf("read private session attachment: %w", err)
	}
	if readMeta != meta || uint64(len(data)) != meta.SizeBytes || attachmentDigest(data) != meta.ContentSHA256 {
		return nil, ErrInvalidPrivateAttachment
	}
	return data, nil
}

func validAttachmentScope(scope Scope, kind string) bool {
	return scope.OwnerID != 0 && scope.SessionID != 0 && (kind == StateKind || kind == OutputKind)
}

func matchesAttachment(meta PrivateAttachmentMetadata, scope Scope, kind string) bool {
	digest, err := hex.DecodeString(meta.ContentSHA256)
	return err == nil && len(digest) == sha256.Size && hex.EncodeToString(digest) == meta.ContentSHA256 &&
		meta.AttachmentID != 0 && meta.InternalOnly && meta.Vetted && meta.SizeBytes > 0 &&
		meta.OwnerUserID == scope.OwnerID && meta.ObjectType == kind &&
		meta.EntityID == attachmentEntity(scope, meta.ContentSHA256) &&
		meta.Filename == attachmentFilename(kind) && meta.ContentType == attachmentContentType(kind)
}

func attachmentFilename(kind string) string {
	if kind == StateKind {
		return "state.pb.zst"
	}
	return "output.json"
}

func attachmentContentType(kind string) string {
	if kind == StateKind {
		return StateContentType
	}
	return OutputContentType
}

func attachmentEntity(scope Scope, digest string) string {
	return fmt.Sprintf("agentfs/%d/%d/%s", scope.OwnerID, scope.SessionID, digest)
}

func attachmentDigest(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}
