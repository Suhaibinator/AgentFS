package session

import (
	"context"
	"errors"
	"testing"
)

func TestPrivateAttachmentsRoundTrip(t *testing.T) {
	ctx := context.Background()
	scope := Scope{OwnerID: 7, SessionID: 11}
	data := []byte(`{"version":1}`)
	for kind, want := range map[string]struct{ filename, contentType string }{
		StateKind:  {"state.pb.zst", "application/zstd"},
		OutputKind: {"output.json", "application/json"},
	} {
		t.Run(kind, func(t *testing.T) {
			var stored PrivateAttachmentMetadata
			var key string
			adapter, err := NewPrivateAttachments(
				func(_ context.Context, in PrivateAttachmentInput) (PrivateAttachmentMetadata, error) {
					if in.UserID != scope.OwnerID || in.ObjectType != kind || in.Filename != want.filename ||
						in.ContentType != want.contentType || string(in.Data) != string(data) {
						t.Fatalf("unexpected store input: %+v", in)
					}
					if key != "" && in.EntityID != key {
						t.Fatalf("retry used a different entity: %q vs %q", in.EntityID, key)
					}
					key = in.EntityID
					stored = PrivateAttachmentMetadata{
						AttachmentID:  19,
						OwnerUserID:   in.UserID,
						ObjectType:    in.ObjectType,
						EntityID:      in.EntityID,
						Filename:      in.Filename,
						ContentType:   in.ContentType,
						ContentSHA256: attachmentDigest(in.Data),
						SizeBytes:     uint64(len(in.Data)),
						InternalOnly:  true,
						Vetted:        true,
					}
					return stored, nil
				},
				func(_ context.Context, id uint64) (PrivateAttachmentMetadata, error) {
					if id != stored.AttachmentID {
						t.Fatalf("lookup ID = %d", id)
					}
					return stored, nil
				},
				func(_ context.Context, id, maxBytes uint64) ([]byte, PrivateAttachmentMetadata, error) {
					if id != stored.AttachmentID || maxBytes != uint64(len(data)) {
						t.Fatalf("read ID = %d, limit = %d", id, maxBytes)
					}
					return data, stored, nil
				},
			)
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				id, err := adapter.Put(ctx, scope, kind, data)
				if err != nil || id != 19 {
					t.Fatalf("Put() = %d, %v", id, err)
				}
			}
			if want := "agentfs/7/11/" + attachmentDigest(data); key != want {
				t.Fatalf("entity key = %q, want %q", key, want)
			}
			got, err := adapter.Get(ctx, scope, kind, 19, len(data)+1)
			if err != nil || string(got) != string(data) {
				t.Fatalf("Get() = %q, %v", got, err)
			}
		})
	}
}

func TestPrivateAttachmentsRejectsMetadataBeforeReading(t *testing.T) {
	ctx := context.Background()
	scope, data, valid := privateAttachmentFixture()
	for name, alter := range map[string]func(*PrivateAttachmentMetadata){
		"ID":    func(meta *PrivateAttachmentMetadata) { meta.AttachmentID++ },
		"owner": func(meta *PrivateAttachmentMetadata) { meta.OwnerUserID++ },
		"session": func(meta *PrivateAttachmentMetadata) {
			meta.EntityID = attachmentEntity(Scope{OwnerID: 7, SessionID: 12}, meta.ContentSHA256)
		},
		"kind":          func(meta *PrivateAttachmentMetadata) { meta.ObjectType = OutputKind },
		"filename":      func(meta *PrivateAttachmentMetadata) { meta.Filename = "other.json" },
		"content type":  func(meta *PrivateAttachmentMetadata) { meta.ContentType = "text/plain" },
		"ordinary blob": func(meta *PrivateAttachmentMetadata) { meta.InternalOnly = false },
		"unvetted blob": func(meta *PrivateAttachmentMetadata) { meta.Vetted = false },
		"size":          func(meta *PrivateAttachmentMetadata) { meta.SizeBytes++ },
		"digest":        func(meta *PrivateAttachmentMetadata) { meta.ContentSHA256 = attachmentDigest([]byte("other")) },
	} {
		t.Run(name, func(t *testing.T) {
			meta := valid
			alter(&meta)
			adapter := &PrivateAttachments{
				lookup: func(context.Context, uint64) (PrivateAttachmentMetadata, error) {
					return meta, nil
				},
				read: func(context.Context, uint64, uint64) ([]byte, PrivateAttachmentMetadata, error) {
					t.Fatal("read accessed an attachment with invalid metadata")
					return nil, PrivateAttachmentMetadata{}, nil
				},
			}
			got, err := adapter.Get(ctx, scope, StateKind, valid.AttachmentID, len(data))
			want := ErrAttachmentNotFound
			if name == "size" {
				want = ErrAttachmentTooLarge
			}
			if got != nil || !errors.Is(err, want) {
				t.Fatalf("Get() = %q, %v", got, err)
			}
		})
	}
}

func TestPrivateAttachmentsRejectsReadbackChanges(t *testing.T) {
	ctx := context.Background()
	scope, data, valid := privateAttachmentFixture()
	otherOwner := valid
	otherOwner.OwnerUserID++
	for name, test := range map[string]struct {
		data []byte
		meta PrivateAttachmentMetadata
	}{
		"size changed":   {append([]byte(" "), data...), valid},
		"digest changed": {[]byte(`{"version":2}`), valid},
		"owner changed":  {data, otherOwner},
	} {
		t.Run(name, func(t *testing.T) {
			adapter := &PrivateAttachments{
				lookup: func(context.Context, uint64) (PrivateAttachmentMetadata, error) {
					return valid, nil
				},
				read: func(context.Context, uint64, uint64) ([]byte, PrivateAttachmentMetadata, error) {
					return test.data, test.meta, nil
				},
			}
			got, err := adapter.Get(ctx, scope, StateKind, valid.AttachmentID, len(data))
			if got != nil || !errors.Is(err, ErrInvalidPrivateAttachment) {
				t.Fatalf("Get() = %q, %v", got, err)
			}
		})
	}
}

func privateAttachmentFixture() (Scope, []byte, PrivateAttachmentMetadata) {
	scope := Scope{OwnerID: 7, SessionID: 11}
	data := []byte(`{"version":1}`)
	digest := attachmentDigest(data)
	return scope, data, PrivateAttachmentMetadata{
		AttachmentID:  19,
		OwnerUserID:   scope.OwnerID,
		ObjectType:    StateKind,
		EntityID:      attachmentEntity(scope, digest),
		Filename:      "state.pb.zst",
		ContentType:   StateContentType,
		ContentSHA256: digest,
		SizeBytes:     uint64(len(data)),
		InternalOnly:  true,
		Vetted:        true,
	}
}
