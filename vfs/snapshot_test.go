package vfs

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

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
	// Every field of the Go state has a counterpart in the schema.
	fields := reflect.TypeFor[State]().NumField()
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
	message, err := gunzipSnapshot(first, testLimit)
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
	// The gzip header records no name, comment or time.
	z, err := gzip.NewReader(bytes.NewReader(first))
	if err != nil {
		t.Fatal(err)
	}
	if z.Header.Name != "" || z.Header.Comment != "" || !z.Header.ModTime.IsZero() || z.Header.Extra != nil {
		t.Fatalf("gzip header = %+v", z.Header)
	}
}

// encodeMessage compresses a hand-built message as EncodeState would.
func encodeMessage(t *testing.T, m *statepb.State) []byte {
	t.Helper()
	data, err := proto.MarshalOptions{Deterministic: true}.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return gzipBytes(t, data)
}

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
	cases := map[string][]byte{
		"empty":              nil,
		"JSON":               []byte(`{"cwd":"/"}`),
		"header only":        valid[:10],
		"truncated trailer":  valid[:len(valid)-1],
		"truncated data":     valid[:len(valid)/2],
		"corrupt data":       flip(len(valid) / 2),
		"corrupt checksum":   flip(len(valid) - 6),
		"corrupt size":       flip(len(valid) - 2),
		"trailing garbage":   append(bytes.Clone(valid), 'x'),
		"trailing zeros":     append(bytes.Clone(valid), make([]byte, 16)...),
		"two members":        append(bytes.Clone(valid), valid...),
		"not a message":      gzipBytes(t, []byte{0xff, 0xff, 0xff}),
		"compressed nothing": gzipBytes(t, nil),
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

func TestDecodeStopsAGzipBombAtTheLimit(t *testing.T) {
	bomb := gzipBytes(t, make([]byte, 64<<20))
	// The trailer claims the true size, and then one that understates it.
	understated := bytes.Clone(bomb)
	copy(understated[len(understated)-4:], []byte{1, 0, 0, 0})
	for name, data := range map[string][]byte{"true size": bomb, "understated size": understated} {
		t.Run(name, func(t *testing.T) {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			_, err := DecodeState(data, testLimit)
			runtime.ReadMemStats(&after)
			if !errors.Is(err, ErrStateTooLarge) {
				t.Fatalf("bomb decoded with %v", err)
			}
			// The output buffer grows to the limit, from the start when the
			// trailer is right and by doubling when it understates the size.
			// Without the limit, decoding would allocate the bomb's 64 MiB.
			if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 8*testLimit {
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
	b.Logf("%d files, %d blob bytes; protobuf %d, snapshot %d, JSON %d, JSON with gzip %d bytes",
		len(s.Blobs), blobBytes(s), len(encoded), len(snapshot), len(asJSON), len(gzipBytes(b, asJSON)))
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
	// The parts of Encode and Decode: the message alone, and gzip alone.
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
	b.Run("Gzip", func(b *testing.B) {
		b.SetBytes(int64(len(encoded)))
		for b.Loop() {
			gzipBytes(b, encoded)
		}
	})
	b.Run("Gunzip", func(b *testing.B) {
		b.SetBytes(int64(len(encoded)))
		for b.Loop() {
			if _, err := gunzipSnapshot(snapshot, limit); err != nil {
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
