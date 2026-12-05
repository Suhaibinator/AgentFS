package vfs

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"sync"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Suhaibinator/AgentFS/vfs/internal/statepb"
)

// ErrStateTooLarge reports a snapshot over the state byte limit.
var ErrStateTooLarge = errors.New("workspace snapshot exceeds state byte limit")

var errSnapshotLimit = errors.New("invalid workspace snapshot byte limit")

// gzipWriters reuses compressors, which allocate about a megabyte each.
var gzipWriters = sync.Pool{New: func() any {
	z, _ := gzip.NewWriterLevel(nil, gzip.BestSpeed)
	return z
}}

// EncodeState validates s and returns its snapshot: the deterministic
// encoding of s as an agentfs.state.v1 State message (vfs/internal/statepb),
// compressed as a single gzip member at gzip.BestSpeed with an empty header.
// Equal states have identical snapshots. It returns ErrStateTooLarge if the
// message or the snapshot exceeds maxBytes.
func EncodeState(s *State, maxBytes int) ([]byte, error) {
	if maxBytes < 1 {
		return nil, errSnapshotLimit
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	encoded, err := marshalState(s)
	if err != nil {
		return nil, err
	}
	if len(encoded) > maxBytes {
		return nil, ErrStateTooLarge
	}
	var out bytes.Buffer
	out.Grow(len(encoded)/4 + 64)
	z := gzipWriters.Get().(*gzip.Writer)
	defer gzipWriters.Put(z)
	z.Reset(&out)
	if _, err := z.Write(encoded); err != nil {
		return nil, err
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	if out.Len() > maxBytes {
		return nil, ErrStateTooLarge
	}
	return out.Bytes(), nil
}

// StateDigest returns the SHA-256 digest of the message that EncodeState
// would compress for s. Two states have the same digest exactly when they
// have the same snapshot, but computing it skips validation and compression,
// which take most of EncodeState's time.
func StateDigest(s *State) ([sha256.Size]byte, error) {
	encoded, err := marshalState(s)
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(encoded), nil
}

func marshalState(s *State) ([]byte, error) {
	message, err := stateToProto(s)
	if err != nil {
		return nil, err
	}
	encoded, err := proto.MarshalOptions{Deterministic: true}.Marshal(message)
	if err != nil {
		return nil, fmt.Errorf("encode workspace snapshot: %w", err)
	}
	return encoded, nil
}

// DecodeState returns the validated state in a snapshot written by
// EncodeState. It returns ErrStateTooLarge if the snapshot or its
// decompressed message exceeds maxBytes, and stops decompressing at that
// limit. It rejects any other input: data after the gzip member, fields that
// the schema does not define, and states that fail Validate.
func DecodeState(snapshot []byte, maxBytes int) (*State, error) {
	if maxBytes < 1 {
		return nil, errSnapshotLimit
	}
	if len(snapshot) > maxBytes {
		return nil, ErrStateTooLarge
	}
	encoded, err := gunzipSnapshot(snapshot, maxBytes)
	if err != nil {
		return nil, err
	}
	var message statepb.State
	if err := proto.Unmarshal(encoded, &message); err != nil {
		return nil, fmt.Errorf("decode workspace snapshot: %w", err)
	}
	if err := rejectUnknownFields(message.ProtoReflect()); err != nil {
		return nil, fmt.Errorf("decode workspace snapshot: %w", err)
	}
	s, err := stateFromProto(&message)
	if err != nil {
		return nil, fmt.Errorf("decode workspace snapshot: %w", err)
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return s, nil
}

// gunzipSnapshot decompresses exactly one gzip member, reading at most one
// byte more than maxBytes from it.
func gunzipSnapshot(snapshot []byte, maxBytes int) ([]byte, error) {
	source := bytes.NewReader(snapshot)
	z, err := gzip.NewReader(source)
	if errors.Is(err, io.EOF) {
		return nil, errors.New("decode workspace snapshot: empty snapshot")
	}
	if err != nil {
		return nil, fmt.Errorf("decode workspace snapshot: %w", err)
	}
	z.Multistream(false)
	// The gzip trailer records the decompressed size modulo 2^32. Trust it
	// only to size the buffer, never beyond the limit.
	size := uint64(binary.LittleEndian.Uint32(snapshot[len(snapshot)-4:]))
	size = min(size, uint64(maxBytes))
	var out bytes.Buffer
	out.Grow(int(size) + bytes.MinRead)
	if _, err := out.ReadFrom(io.LimitReader(z, int64(maxBytes)+1)); err != nil {
		return nil, fmt.Errorf("decode workspace snapshot: %w", err)
	}
	if out.Len() > maxBytes {
		return nil, ErrStateTooLarge
	}
	// gzip.Reader reads a bytes.Reader byte by byte, so the member ends
	// exactly where the source position is now.
	if source.Len() != 0 {
		return nil, errors.New("decode workspace snapshot: data after the gzip member")
	}
	return out.Bytes(), nil
}

// rejectUnknownFields fails if m or a message within it holds fields the
// schema does not define. A worker would otherwise drop them on its next save.
func rejectUnknownFields(m protoreflect.Message) error {
	if len(m.GetUnknown()) != 0 {
		return fmt.Errorf("unknown field in %s", m.Descriptor().FullName())
	}
	var err error
	m.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		switch {
		case field.IsMap():
			if field.MapValue().Message() != nil {
				value.Map().Range(func(_ protoreflect.MapKey, v protoreflect.Value) bool {
					err = rejectUnknownFields(v.Message())
					return err == nil
				})
			}
		case field.IsList():
			if field.Message() != nil {
				list := value.List()
				for i := 0; i < list.Len() && err == nil; i++ {
					err = rejectUnknownFields(list.Get(i).Message())
				}
			}
		case field.Message() != nil:
			err = rejectUnknownFields(value.Message())
		}
		return err == nil
	})
	return err
}

// stateToProto shares s's maps and byte slices with the returned message.
func stateToProto(s *State) (*statepb.State, error) {
	message := &statepb.State{
		Cwd:               s.Cwd,
		Env:               s.Env,
		Functions:         s.Functions,
		Blobs:             s.Blobs,
		Modified:          s.Modified,
		ModificationClock: s.ModificationClock,
	}
	if len(s.Mounts) != 0 {
		message.Mounts = make(map[string]*statepb.Mount, len(s.Mounts))
		for root, m := range s.Mounts {
			message.Mounts[root] = &statepb.Mount{
				Provider: m.Provider, Repository: m.Repository, Commit: m.Commit,
				Branch: m.Branch, DetachedAt: m.DetachedAt,
			}
		}
	}
	var err error
	if message.Overlay, err = nodesToProto(s.Overlay); err != nil {
		return nil, err
	}
	if message.Index, err = nodesToProto(s.Index); err != nil {
		return nil, err
	}
	if len(s.Pending) != 0 {
		message.Pending = make(map[string]*statepb.CommitChain, len(s.Pending))
		for root, chain := range s.Pending {
			commits := make([]*statepb.LocalCommit, len(chain))
			for i, c := range chain {
				changes, err := nodesToProto(c.Changes)
				if err != nil {
					return nil, err
				}
				commits[i] = &statepb.LocalCommit{Id: c.ID, Message: c.Message, Changes: changes}
				if !c.CreatedAt.IsZero() {
					commits[i].CreatedAt = timestamppb.New(c.CreatedAt)
				}
			}
			message.Pending[root] = &statepb.CommitChain{Commits: commits}
		}
	}
	return message, nil
}

func stateFromProto(message *statepb.State) (*State, error) {
	s := &State{
		Cwd:               message.GetCwd(),
		Env:               message.GetEnv(),
		Functions:         message.GetFunctions(),
		Blobs:             message.GetBlobs(),
		Modified:          message.GetModified(),
		ModificationClock: message.GetModificationClock(),
		Mounts:            make(map[string]Mount, len(message.GetMounts())),
		Pending:           make(map[string][]LocalCommit, len(message.GetPending())),
	}
	for root, m := range message.GetMounts() {
		s.Mounts[root] = Mount{
			Provider: m.GetProvider(), Repository: m.GetRepository(), Commit: m.GetCommit(),
			Branch: m.GetBranch(), DetachedAt: m.GetDetachedAt(),
		}
	}
	var err error
	if s.Overlay, err = nodesFromProto(message.GetOverlay()); err != nil {
		return nil, err
	}
	if s.Index, err = nodesFromProto(message.GetIndex()); err != nil {
		return nil, err
	}
	for root, chain := range message.GetPending() {
		commits := make([]LocalCommit, len(chain.GetCommits()))
		for i, c := range chain.GetCommits() {
			commits[i] = LocalCommit{ID: c.GetId(), Message: c.GetMessage()}
			if c.CreatedAt != nil {
				if err := c.CreatedAt.CheckValid(); err != nil {
					return nil, fmt.Errorf("commit %q: %w", c.GetId(), err)
				}
				commits[i].CreatedAt = c.CreatedAt.AsTime()
			}
			if commits[i].Changes, err = nodesFromProto(c.GetChanges()); err != nil {
				return nil, err
			}
		}
		s.Pending[root] = commits
	}
	s.InitMaps()
	return s, nil
}

var nodeKinds = map[string]statepb.NodeKind{
	File:   statepb.NodeKind_NODE_KIND_FILE,
	Dir:    statepb.NodeKind_NODE_KIND_DIR,
	Delete: statepb.NodeKind_NODE_KIND_DELETE,
}

func nodesToProto(nodes map[string]Node) (map[string]*statepb.Node, error) {
	if len(nodes) == 0 {
		return nil, nil
	}
	out := make(map[string]*statepb.Node, len(nodes))
	for p, node := range nodes {
		kind, ok := nodeKinds[node.Kind]
		if !ok {
			return nil, fmt.Errorf("%q: unknown node kind %q", p, node.Kind)
		}
		out[p] = &statepb.Node{Kind: kind, ContentRef: node.Ref, Mode: uint32(node.Mode)}
	}
	return out, nil
}

func nodesFromProto(nodes map[string]*statepb.Node) (map[string]Node, error) {
	out := make(map[string]Node, len(nodes))
	for p, node := range nodes {
		var kind string
		switch node.GetKind() {
		case statepb.NodeKind_NODE_KIND_FILE:
			kind = File
		case statepb.NodeKind_NODE_KIND_DIR:
			kind = Dir
		case statepb.NodeKind_NODE_KIND_DELETE:
			kind = Delete
		default:
			return nil, fmt.Errorf("%q: unknown node kind %d", p, node.GetKind())
		}
		out[p] = Node{Kind: kind, Ref: node.GetContentRef(), Mode: fs.FileMode(node.GetMode())}
	}
	return out, nil
}
