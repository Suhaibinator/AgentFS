package vfs

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"sync"

	"github.com/klauspost/compress/zstd"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Suhaibinator/AgentFS/vfs/internal/statepb"
)

// ErrStateTooLarge reports a snapshot over the state byte limit.
var ErrStateTooLarge = errors.New("workspace snapshot exceeds state byte limit")

// MaxStateLimit is the largest byte limit EncodeState and DecodeState accept.
const MaxStateLimit = 1 << 30

var errSnapshotLimit = fmt.Errorf("workspace snapshot byte limit must be from 1 to %d", MaxStateLimit)

// The encoder and decoder are safe for concurrent EncodeAll and DecodeAll
// calls. Each keeps one set of buffers per concurrent call.
var (
	zstdEncoder = sync.OnceValue(func() *zstd.Encoder {
		e, err := zstd.NewWriter(nil,
			zstd.WithEncoderLevel(zstd.SpeedFastest),
			zstd.WithEncoderCRC(true),
			// A single-segment frame always records its content size.
			zstd.WithSingleSegment(true))
		if err != nil {
			panic(err)
		}
		return e
	})
	zstdDecoder = sync.OnceValue(func() *zstd.Decoder {
		d, err := zstd.NewReader(nil,
			zstd.WithDecoderConcurrency(0),
			zstd.WithDecoderMaxMemory(MaxStateLimit),
			zstd.WithDecoderMaxWindow(MaxStateLimit),
			zstd.WithDecodeAllCapLimit(true))
		if err != nil {
			panic(err)
		}
		return d
	})
)

// EncodeState validates s and returns its snapshot: the deterministic
// encoding of s as an agentfs.state.v1 State message (vfs/internal/statepb),
// compressed as a single Zstandard frame at the fastest level with its
// content size and checksum. Equal states have identical snapshots. It
// returns ErrStateTooLarge if the message or the snapshot exceeds maxBytes.
func EncodeState(s *State, maxBytes int) ([]byte, error) {
	if maxBytes < 1 || maxBytes > MaxStateLimit {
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
	snapshot := zstdEncoder().EncodeAll(encoded, make([]byte, 0, len(encoded)/4+64))
	if len(snapshot) > maxBytes {
		return nil, ErrStateTooLarge
	}
	return snapshot, nil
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
// limit. It rejects any other input: anything but one checksummed frame with
// its content size and no dictionary, fields that the schema does not
// define, and states that fail Validate.
func DecodeState(snapshot []byte, maxBytes int) (*State, error) {
	if maxBytes < 1 || maxBytes > MaxStateLimit {
		return nil, errSnapshotLimit
	}
	if len(snapshot) > maxBytes {
		return nil, ErrStateTooLarge
	}
	encoded, err := decompressSnapshot(snapshot, maxBytes)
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

// decompressSnapshot decompresses exactly one frame. Its header must declare
// a content size within maxBytes, which sizes the only output buffer.
func decompressSnapshot(snapshot []byte, maxBytes int) ([]byte, error) {
	var header zstd.Header
	if err := header.Decode(snapshot); err != nil {
		return nil, fmt.Errorf("decode workspace snapshot: %w", err)
	}
	switch {
	case header.Skippable:
		return nil, errors.New("decode workspace snapshot: skippable frame")
	case header.DictionaryID != 0:
		return nil, errors.New("decode workspace snapshot: frame uses a dictionary")
	case !header.HasFCS:
		return nil, errors.New("decode workspace snapshot: frame has no content size")
	case !header.HasCheckSum:
		return nil, errors.New("decode workspace snapshot: frame has no checksum")
	case header.FrameContentSize > uint64(maxBytes) || header.WindowSize > uint64(maxBytes):
		return nil, ErrStateTooLarge
	}
	if size, err := frameSize(snapshot, header); err != nil {
		return nil, fmt.Errorf("decode workspace snapshot: %w", err)
	} else if size != len(snapshot) {
		return nil, errors.New("decode workspace snapshot: data after the frame")
	}
	// The decoder stops at the buffer's capacity, so a frame that holds more
	// than its declared size fails without allocating more.
	out, err := zstdDecoder().DecodeAll(snapshot, make([]byte, 0, header.FrameContentSize))
	if err != nil {
		return nil, fmt.Errorf("decode workspace snapshot: %w", err)
	}
	if uint64(len(out)) != header.FrameContentSize {
		return nil, errors.New("decode workspace snapshot: content size mismatch")
	}
	return out, nil
}

// frameSize returns the length of the frame at the start of data by walking
// its block headers (RFC 8878, section 3.1.1.2).
func frameSize(data []byte, header zstd.Header) (int, error) {
	n := header.HeaderSize
	for {
		if len(data)-n < 3 {
			return 0, io.ErrUnexpectedEOF
		}
		block := uint32(data[n]) | uint32(data[n+1])<<8 | uint32(data[n+2])<<16
		n += 3
		size := int(block >> 3)
		switch block >> 1 & 3 {
		case 0, 2: // raw, compressed
		case 1: // run of one repeated byte
			size = 1
		default:
			return 0, errors.New("reserved block type")
		}
		if len(data)-n < size {
			return 0, io.ErrUnexpectedEOF
		}
		n += size
		if block&1 != 0 {
			break
		}
	}
	if header.HasCheckSum {
		n += 4
	}
	if n > len(data) {
		return 0, io.ErrUnexpectedEOF
	}
	return n, nil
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
