package snapshot

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/Suhaibinator/AgentFS/scm"
)

// A pack is a checksummed manifest followed by the original Git blob bytes,
// in manifest order. The cache directory is trusted host storage. Bind the
// checksum to the full cache key so that swapped files also fail validation.
// Check each blob against its verified Git object ID at the point of use.
const headerSize = sha256.Size + 8

var errCorrupt = errors.New("invalid snapshot pack")

type span struct {
	offset int64
	length int
	oid    string
}

type manifest struct {
	header []byte
	bodies [][]byte
}

func checksum(name string, metadata []byte) []byte {
	h := sha256.New()
	io.WriteString(h, name)
	h.Write(metadata)
	return h.Sum(nil)
}

func encodeManifest(ctx context.Context, name string, t *tree) (manifest, int64, error) {
	var m manifest
	var total int64
	b := make([]byte, headerSize)
	for _, dir := range slices.Sorted(maps.Keys(t.dirs)) {
		for _, e := range t.dirs[dir] {
			if err := ctx.Err(); err != nil {
				return manifest{}, 0, err
			}
			full := path.Join(dir, e.Name)
			b = binary.LittleEndian.AppendUint32(b, uint32(len(full)))
			b = append(b, full...)
			b = binary.LittleEndian.AppendUint32(b, uint32(e.Mode))
			b = append(b, byte(len(e.OID)))
			b = append(b, e.OID...)
			data, ok := t.files[full]
			if !ok {
				data, ok = t.fetched[full]
			}
			if !ok && !e.Mode.IsDir() && e.Mode != fs.ModeIrregular {
				return manifest{}, 0, errCorrupt
			}
			// A gitlink has no body. A legacy 100664 file has the same
			// adapter mode, but its blob may have length zero.
			size := int64(len(data))
			if !ok {
				size = -1
			}
			b = binary.LittleEndian.AppendUint64(b, uint64(size))
			if len(data) > 0 {
				m.bodies = append(m.bodies, data)
			}
			total += int64(len(data))
		}
	}
	binary.LittleEndian.PutUint64(b[sha256.Size:], uint64(len(b)-headerSize))
	copy(b, checksum(name, b[sha256.Size:]))
	m.header = b
	return m, total + int64(len(b)), nil
}

func writePack(ctx context.Context, w io.Writer, m manifest) error {
	out := bufio.NewWriterSize(w, 64<<10)
	if _, err := out.Write(m.header); err != nil {
		return err
	}
	for _, data := range m.bodies {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := out.Write(data); err != nil {
			return err
		}
	}
	return out.Flush()
}

func (item *diskItem) load(ctx context.Context, k key, c Config) (*tree, error) {
	f, release, err := item.reader(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() != item.size || item.size < headerSize {
		return nil, errCorrupt
	}
	var header [headerSize]byte
	if _, err := f.ReadAt(header[:], 0); err != nil {
		return nil, err
	}
	n := int64(binary.LittleEndian.Uint64(header[sha256.Size:]))
	if n < 0 || n > item.size-headerSize || int64(int(n)) != n {
		return nil, errCorrupt
	}
	if n > c.MaxCacheBytes {
		return nil, errPackLimit
	}
	metadata := make([]byte, 8+int(n))
	copy(metadata, header[sha256.Size:])
	if _, err := f.ReadAt(metadata[8:], headerSize); err != nil {
		return nil, err
	}
	if !bytes.Equal(header[:sha256.Size], checksum(item.name, metadata)) {
		return nil, errCorrupt
	}
	t := &tree{key: k, size: 512 + int64(len(k.repo)+len(k.commit)), dirs: map[string][]scm.TreeEntry{"": nil}, disk: item, offsets: make(map[string]span)}
	offset := int64(headerSize) + n
	b := metadata[8:]
	for i := 0; len(b) > 0; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(b) < 4 {
			return nil, errCorrupt
		}
		length := int(binary.LittleEndian.Uint32(b))
		b = b[4:]
		if length <= 0 || length > len(b)-5 {
			return nil, errCorrupt
		}
		full := string(b[:length])
		mode := fs.FileMode(binary.LittleEndian.Uint32(b[length:]))
		idLen := int(b[length+4])
		b = b[length+5:]
		if (idLen != 40 && idLen != 64) || len(b) < idLen+8 || !validPath(full) {
			return nil, errCorrupt
		}
		oid := string(b[:idLen])
		size := int64(binary.LittleEndian.Uint64(b[idLen:]))
		b = b[idLen+8:]
		hasBody := size != -1
		if !hasBody {
			if !mode.IsDir() && mode != fs.ModeIrregular {
				return nil, errCorrupt
			}
			size = 0
		} else if mode.IsDir() || size < 0 || size > item.size-offset || int64(int(size)) != size {
			return nil, errCorrupt
		}
		t.size += entryOverhead(full)
		if i >= c.MaxEntries || size > c.MaxEntryBytes || t.size > c.MaxCacheBytes {
			return nil, errPackLimit
		}
		dir, base := parentDir(full), path.Base(full)
		entries, ok := t.dirs[dir]
		if !ok || len(entries) > 0 && entries[len(entries)-1].Name >= base {
			return nil, errCorrupt
		}
		t.dirs[dir] = append(entries, scm.TreeEntry{Name: base, Mode: mode, OID: oid})
		if mode.IsDir() {
			t.dirs[full] = nil
		} else if hasBody {
			t.offsets[full] = span{offset, int(size), oid}
		}
		offset += size
	}
	if offset != item.size {
		return nil, errCorrupt
	}
	return t, nil
}

var errPackLimit = errors.New("snapshot exceeds wrapper limits")

func (item *diskItem) read(ctx context.Context, part span) ([]byte, error) {
	f, release, err := item.reader(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	b := make([]byte, part.length)
	if _, err := f.ReadAt(b, part.offset); err != nil {
		return nil, err
	}
	hash := sha1.New
	if len(part.oid) == 64 {
		hash = sha256.New
	}
	if !strings.EqualFold(hex.EncodeToString(objectID(hash, "blob", b)), part.oid) {
		return nil, errCorrupt
	}
	return b, ctx.Err()
}
