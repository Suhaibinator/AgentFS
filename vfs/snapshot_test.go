package vfs

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Suhaibinator/AgentFS/vfs/internal/statepb"
)

const testLimit = 1 << 20

func roundTrip(t *testing.T, s *State) *State {
	t.Helper()
	data, err := EncodeState(s, testLimit)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := DecodeState(data, testLimit)
	if err != nil {
		t.Fatal(err)
	}
	return restored
}

// richState uses every node kind and file mode, both kinds of mount, staged
// and committed changes, and bytes that are not UTF-8.
func richState() *State {
	s := NewState()
	s.Cwd = "/code/repo/sub"
	s.Env["PAGER"] = "cat"
	s.Env["RAW"] = "\xff\x00bytes"
	s.Env["EMPTY"] = ""
	s.Functions["emit"] = []byte("emit() { echo '\xff'; }")
	s.Mounts["/code/repo"] = Mount{Provider: "memory", Repository: "example", Commit: "base", Branch: "main"}
	s.Mounts["/code/tagged"] = Mount{Provider: "github", Repository: "o/r", Commit: "c0ffee", DetachedAt: "refs/tags/v1.0"}
	s.Mounts["/code/bare"] = Mount{Provider: "gitlab", Repository: "g/p", Commit: "abc"}
	file := func(contents string, mode fs.FileMode) Node {
		return Node{Kind: File, Ref: s.storeBlob([]byte(contents)), Mode: mode}
	}
	s.Overlay["/scratch"] = Node{Kind: Dir}
	s.Overlay["/scratch/dir"] = Node{Kind: Dir, Mode: fs.ModeDir | 0o750}
	s.Overlay["/scratch/empty"] = file("", 0o644)
	s.Overlay["/scratch/tool"] = file("#!/bin/sh\n", 0o755)
	s.Overlay["/scratch/link"] = file("tool", fs.ModeSymlink|0o777)
	s.Overlay["/code/repo/gone"] = Node{Kind: Delete}
	s.Overlay["/code/repo/file"] = file("working", 0o644)
	s.Index["/code/repo/file"] = file("staged", 0o644)
	s.Index["/code/repo/gone"] = Node{Kind: Delete}
	s.Pending["/code/repo"] = []LocalCommit{
		{
			CreatedAt: time.Date(2026, 12, 5, 1, 2, 3, 456789, time.UTC),
			ID:        "first", Message: "add file\n\nbody \xfe",
			Changes: map[string]Node{"/code/repo/file": file("committed", 0o644), "/code/repo/dir": {Kind: Dir}},
		},
		{ID: "second", Message: "remove", Changes: map[string]Node{"/code/repo/gone": {Kind: Delete}}},
	}
	s.ModificationClock = 7
	s.Modified = map[string]int64{"/scratch/tool": 3, "/code/repo/file": 7}
	return s
}

func TestSnapshotRoundTripsEveryField(t *testing.T) {
	s := richState()
	restored := roundTrip(t, s)
	if !reflect.DeepEqual(restored, s) {
		t.Fatalf("restored state differs:\n got %#v\nwant %#v", restored, s)
	}
	// Only the transient directory version is local to a worker.
	if restored.directoryVersion == nil || restored.directoryVersion == s.directoryVersion {
		t.Fatal("restored state must have a fresh directory version")
	}
	fields := 0
	for field := range reflect.TypeFor[State]().Fields() {
		if field.IsExported() || field.Name != "directoryVersion" {
			fields++
		}
	}
	if got := (&statepb.State{}).ProtoReflect().Descriptor().Fields().Len(); got != fields {
		t.Fatalf("schema has %d fields for the %d of State", got, fields)
	}
	minimal := roundTrip(t, &State{Cwd: "/"})
	if !reflect.DeepEqual(minimal, NewState()) {
		t.Fatalf("minimal state = %#v", minimal)
	}
}

func TestSnapshotIsDeterministic(t *testing.T) {
	first, err := EncodeState(richState(), testLimit)
	if err != nil {
		t.Fatal(err)
	}
	// Maps filled in another order, and a clone, encode identically.
	var previous []byte
	for i := range 20 {
		s := richState()
		for j := range 50 {
			s.Env[fmt.Sprintf("V%d", (j*7+i)%50)] = "x"
			s.Overlay[fmt.Sprintf("/scratch/f%d", (j*11+i)%50)] = Node{Kind: Dir}
		}
		a, err := EncodeState(s, testLimit)
		if err != nil {
			t.Fatal(err)
		}
		b, err := EncodeState(s.Clone(), testLimit)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(a, b) {
			t.Fatal("a clone encoded differently")
		}
		if i > 0 && !bytes.Equal(a, previous) {
			t.Fatal("insertion order changed the snapshot")
		}
		previous = a
	}
	again, err := EncodeState(richState(), testLimit)
	if err != nil || !bytes.Equal(first, again) {
		t.Fatalf("equal states encoded differently: %v", err)
	}
	// The digest identifies the message inside the snapshot.
	message, err := decompressSnapshot(first, testLimit)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := StateDigest(richState())
	if err != nil || digest != sha256.Sum256(message) {
		t.Fatalf("digest %x does not match the snapshot: %v", digest, err)
	}
	changed := richState()
	changed.Env["PAGER"] = "less"
	if other, err := StateDigest(changed); err != nil || other == digest {
		t.Fatalf("a changed state kept its digest: %v", err)
	}
	// One frame with its content size and checksum, and no dictionary.
	var header zstd.Header
	if err := header.Decode(first); err != nil {
		t.Fatal(err)
	}
	if header.Skippable || !header.HasFCS || header.FrameContentSize != uint64(len(message)) ||
		!header.HasCheckSum || header.DictionaryID != 0 {
		t.Fatalf("frame header = %+v", header)
	}
	if size, err := frameSize(first, header); err != nil || size != len(first) {
		t.Fatalf("frame is %d of %d bytes: %v", size, len(first), err)
	}
	// Another encoder with the same options writes the same frame.
	if other := zstdBytes(t, message); !bytes.Equal(other, first) {
		t.Fatal("a new encoder wrote a different frame")
	}
}

func TestSnapshotsEncodeAndDecodeConcurrently(t *testing.T) {
	want, err := EncodeState(richState(), testLimit)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 4 * runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for range 20 {
				got, err := EncodeState(richState(), testLimit)
				if err != nil || !bytes.Equal(got, want) {
					t.Errorf("concurrent encode differs: %v", err)
					return
				}
				if _, err := DecodeState(got, testLimit); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
}

// encodeMessage compresses a hand-built message as EncodeState would.
func encodeMessage(t *testing.T, m *statepb.State) []byte {
	t.Helper()
	data, err := proto.MarshalOptions{Deterministic: true}.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return zstdBytes(t, data)
}

// zstdBytes compresses data with EncodeState's options and any others.
func zstdBytes(t testing.TB, data []byte, options ...zstd.EOption) []byte {
	t.Helper()
	options = append([]zstd.EOption{zstd.WithEncoderLevel(zstd.SpeedFastest), zstd.WithEncoderCRC(true), zstd.WithSingleSegment(true)}, options...)
	e, err := zstd.NewWriter(nil, options...)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	return e.EncodeAll(data, nil)
}

// gzipBytes compresses data as gzip at BestSpeed, for comparison.
func gzipBytes(t testing.TB, data []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	z, _ := gzip.NewWriterLevel(&out, gzip.BestSpeed)
	if _, err := z.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func validMessage(t *testing.T) *statepb.State {
	t.Helper()
	m, err := stateToProto(richState())
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func unknownField() []byte {
	return protowire.AppendVarint(protowire.AppendTag(nil, 99, protowire.VarintType), 1)
}

func TestDecodeRejectsInvalidSnapshots(t *testing.T) {
	valid, err := EncodeState(richState(), testLimit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeState(valid, testLimit); err != nil {
		t.Fatal(err)
	}
	flip := func(i int) []byte {
		data := bytes.Clone(valid)
		data[i] ^= 0x40
		return data
	}
	var header zstd.Header
	if err := header.Decode(valid); err != nil {
		t.Fatal(err)
	}
	skippable := []byte{0x50, 0x2a, 0x4d, 0x18, 2, 0, 0, 0, 'h', 'i'}
	reserved := bytes.Clone(valid)
	reserved[header.HeaderSize] |= 3 << 1
	message := must(proto.MarshalOptions{Deterministic: true}.Marshal(validMessage(t)))
	// The same frame with a 1 MiB window and no content size: the frame
	// header descriptor sets only the checksum flag.
	noSize := append([]byte{0x28, 0xb5, 0x2f, 0xfd, 0x04, 10 << 3}, valid[header.HeaderSize:]...)
	plain, err := zstd.NewReader(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	if decoded, err := plain.DecodeAll(noSize, nil); err != nil || !bytes.Equal(decoded, message) {
		t.Fatalf("frame without a content size does not decode: %v", err)
	}
	cases := map[string][]byte{
		"empty":                 nil,
		"JSON":                  []byte(`{"cwd":"/"}`),
		"gzip":                  gzipBytes(t, message),
		"header only":           valid[:header.HeaderSize],
		"truncated checksum":    valid[:len(valid)-1],
		"truncated data":        valid[:len(valid)/2],
		"corrupt data":          flip(len(valid) / 2),
		"corrupt checksum":      flip(len(valid) - 1),
		"reserved block type":   reserved,
		"trailing garbage":      append(bytes.Clone(valid), 'x'),
		"trailing zeros":        append(bytes.Clone(valid), make([]byte, 16)...),
		"two frames":            append(bytes.Clone(valid), valid...),
		"skippable frame first": append(bytes.Clone(skippable), valid...),
		"skippable frame after": append(bytes.Clone(valid), skippable...),
		"skippable frame only":  skippable,
		"no content size":       noSize,
		"no checksum":           zstdBytes(t, message, zstd.WithEncoderCRC(false)),
		"dictionary":            zstdBytes(t, message, zstd.WithEncoderDictRaw(7, []byte("dictionary content"))),
		"not a message":         zstdBytes(t, []byte{0xff, 0xff, 0xff}),
		"empty frame":           zstdBytes(t, nil, zstd.WithZeroFrames(true)),
	}
	mutations := map[string]func(*statepb.State){
		"unknown field": func(m *statepb.State) { m.ProtoReflect().SetUnknown(unknownField()) },
		"unknown field in a node": func(m *statepb.State) {
			m.Overlay["/scratch/tool"].ProtoReflect().SetUnknown(unknownField())
		},
		"unknown field in a commit": func(m *statepb.State) {
			m.Pending["/code/repo"].Commits[0].ProtoReflect().SetUnknown(unknownField())
		},
		"unknown field in a time": func(m *statepb.State) {
			m.Pending["/code/repo"].Commits[0].CreatedAt.ProtoReflect().SetUnknown(unknownField())
		},
		"unknown node kind":     func(m *statepb.State) { m.Overlay["/scratch/dir"].Kind = 7 },
		"unspecified node kind": func(m *statepb.State) { m.Overlay["/scratch/dir"].Kind = 0 },
		"invalid time": func(m *statepb.State) {
			m.Pending["/code/repo"].Commits[0].CreatedAt = &timestamppb.Timestamp{Nanos: 2e9}
		},
		"blob under another digest": func(m *statepb.State) {
			ref := m.Overlay["/scratch/tool"].ContentRef
			m.Blobs[ref] = []byte("tampered")
		},
		"unknown blob reference": func(m *statepb.State) {
			m.Overlay["/scratch/tool"].ContentRef = blobRef([]byte("absent"))
		},
		"misnamed blob": func(m *statepb.State) {
			m.Blobs["sha256:00"] = []byte("x")
		},
		"relative working directory": func(m *statepb.State) { m.Cwd = "code" },
	}
	for name, mutate := range mutations {
		m := validMessage(t)
		mutate(m)
		cases[name] = encodeMessage(t, m)
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			s, err := DecodeState(data, testLimit)
			if err == nil {
				t.Fatalf("accepted %x as %+v", data, s)
			}
			t.Log(err)
		})
	}
}

func TestSnapshotLimits(t *testing.T) {
	s := NewState()
	s.Overlay["/big"] = Node{Kind: File, Ref: s.storeBlob(bytes.Repeat([]byte("a"), 4096)), Mode: 0o644}
	if _, err := EncodeState(s, 4096); !errors.Is(err, ErrStateTooLarge) {
		t.Fatalf("encode over the limit: %v", err)
	}
	// The compressed snapshot fits, but its message does not.
	data, err := EncodeState(s, 8192)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > 4096 {
		t.Fatalf("snapshot of repeated bytes is %d bytes", len(data))
	}
	if _, err := DecodeState(data, 4096); !errors.Is(err, ErrStateTooLarge) {
		t.Fatalf("decode over the limit: %v", err)
	}
	if _, err := DecodeState(data, len(data)-1); !errors.Is(err, ErrStateTooLarge) {
		t.Fatalf("snapshot over the limit: %v", err)
	}
	// Incompressible content can grow when compressed. The limit then
	// applies to the snapshot too, so every snapshot written can be read.
	random := make([]byte, 4000)
	rand.Read(random)
	s.Overlay["/big"] = Node{Kind: File, Ref: s.storeBlob(random), Mode: 0o644}
	s.Prune()
	encoded, err := proto.Marshal(must(stateToProto(s)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := EncodeState(s, len(encoded)); !errors.Is(err, ErrStateTooLarge) {
		t.Fatalf("snapshot larger than its message was accepted: %v", err)
	}
	for _, limit := range []int{0, -1} {
		if _, err := EncodeState(s, limit); err == nil {
			t.Fatalf("encode accepted limit %d", limit)
		}
		if _, err := DecodeState(data, limit); err == nil {
			t.Fatalf("decode accepted limit %d", limit)
		}
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestDecodeStopsABombAtTheLimit(t *testing.T) {
	// 64 MiB of zeros in a frame with a 128 KiB window. Its header declares
	// the true content size, and then one within the limit.
	bomb := zstdBytes(t, make([]byte, 64<<20), zstd.WithWindowSize(128<<10), zstd.WithSingleSegment(false))
	var header zstd.Header
	if err := header.Decode(bomb); err != nil || header.SingleSegment || header.FrameContentSize != 64<<20 {
		t.Fatalf("bomb header = %+v, %v", header, err)
	}
	// After the magic number, the descriptor and the window byte comes the
	// four-byte content size.
	understated := bytes.Clone(bomb)
	binary.LittleEndian.PutUint32(understated[6:], testLimit/2)
	if err := header.Decode(understated); err != nil || header.FrameContentSize != testLimit/2 {
		t.Fatalf("understated header = %+v, %v", header, err)
	}
	for name, data := range map[string][]byte{"true size": bomb, "understated size": understated} {
		t.Run(name, func(t *testing.T) {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			_, err := DecodeState(data, testLimit)
			runtime.ReadMemStats(&after)
			if err == nil {
				t.Fatal("bomb decoded")
			}
			t.Log(err)
			// The output buffer holds at most the declared size, which is
			// within the limit, plus the window. Without these bounds,
			// decoding would allocate the bomb's 64 MiB.
			if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 2*testLimit {
				t.Fatalf("decoding a bomb allocated %d bytes for a %d byte limit", allocated, testLimit)
			}
		})
	}
}

// benchmarkState holds this module's Go source as session files, about the
// size of a realistic workspace.
func benchmarkState(b *testing.B) *State {
	b.Helper()
	s := NewState()
	err := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		name := "/src/" + filepath.ToSlash(strings.TrimPrefix(p, "../"))
		for dir := pathDir(name); dir != "/"; dir = pathDir(dir) {
			s.Overlay[dir] = Node{Kind: Dir}
		}
		s.Overlay[name] = Node{Kind: File, Ref: s.storeBlob(data), Mode: 0o644}
		return nil
	})
	if err != nil {
		b.Fatal(err)
	}
	return s
}

func pathDir(p string) string { return p[:max(strings.LastIndexByte(p, '/'), 1)] }

func BenchmarkStateSnapshot(b *testing.B) {
	s := benchmarkState(b)
	const limit = 64 << 20
	snapshot, err := EncodeState(s, limit)
	if err != nil {
		b.Fatal(err)
	}
	encoded := must(proto.MarshalOptions{Deterministic: true}.Marshal(must(stateToProto(s))))
	asJSON, err := json.Marshal(s)
	if err != nil {
		b.Fatal(err)
	}
	b.Logf("%d files, %d blob bytes; protobuf %d, snapshot %d, protobuf with gzip %d, JSON %d, JSON with gzip %d bytes",
		len(s.Blobs), blobBytes(s), len(encoded), len(snapshot), len(gzipBytes(b, encoded)), len(asJSON), len(gzipBytes(b, asJSON)))
	b.Run("Encode", func(b *testing.B) {
		b.SetBytes(int64(len(encoded)))
		for b.Loop() {
			if _, err := EncodeState(s, limit); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Decode", func(b *testing.B) {
		b.SetBytes(int64(len(encoded)))
		for b.Loop() {
			if _, err := DecodeState(snapshot, limit); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Digest", func(b *testing.B) {
		b.SetBytes(int64(len(encoded)))
		for b.Loop() {
			if _, err := StateDigest(s); err != nil {
				b.Fatal(err)
			}
		}
	})
	// The parts of Encode and Decode: the message alone and the compression
	// alone, with gzip at BestSpeed for comparison.
	b.Run("Marshal", func(b *testing.B) {
		b.SetBytes(int64(len(encoded)))
		for b.Loop() {
			if _, err := (proto.MarshalOptions{Deterministic: true}).Marshal(must(stateToProto(s))); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Unmarshal", func(b *testing.B) {
		b.SetBytes(int64(len(encoded)))
		for b.Loop() {
			var m statepb.State
			if err := proto.Unmarshal(encoded, &m); err != nil {
				b.Fatal(err)
			}
			if _, err := stateFromProto(&m); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Compress", func(b *testing.B) {
		b.SetBytes(int64(len(encoded)))
		for b.Loop() {
			zstdEncoder().EncodeAll(encoded, nil)
		}
	})
	b.Run("Decompress", func(b *testing.B) {
		b.SetBytes(int64(len(encoded)))
		for b.Loop() {
			if _, err := decompressSnapshot(snapshot, limit); err != nil {
				b.Fatal(err)
			}
		}
	})
	gzipped := gzipBytes(b, encoded)
	b.Run("Gzip", func(b *testing.B) {
		b.SetBytes(int64(len(encoded)))
		for b.Loop() {
			gzipBytes(b, encoded)
		}
	})
	b.Run("Gunzip", func(b *testing.B) {
		b.SetBytes(int64(len(encoded)))
		for b.Loop() {
			z, err := gzip.NewReader(bytes.NewReader(gzipped))
			if err != nil {
				b.Fatal(err)
			}
			if _, err := io.ReadAll(z); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("EncodeJSON", func(b *testing.B) {
		b.SetBytes(int64(len(encoded)))
		for b.Loop() {
			if _, err := json.Marshal(s); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("DecodeJSON", func(b *testing.B) {
		b.SetBytes(int64(len(encoded)))
		for b.Loop() {
			var restored State
			if err := json.Unmarshal(asJSON, &restored); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Validate", func(b *testing.B) {
		b.SetBytes(int64(len(encoded)))
		for b.Loop() {
			if err := s.Validate(); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func blobBytes(s *State) (n int) {
	for _, data := range s.Blobs {
		n += len(data)
	}
	return n
}
