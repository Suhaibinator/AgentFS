package snapshot

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1" // Git object IDs may use SHA-1 or SHA-256.
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"path"
	"sort"
	"strings"

	"github.com/Suhaibinator/AgentFS/scm"
)

type contextReader struct {
	ctx context.Context
	io.Reader
}

func (r contextReader) Read(data []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(data)
}

func parse(ctx context.Context, k key, archive Archive, config Config) (*tree, error) {
	expected, err := hex.DecodeString(archive.TreeID)
	if err != nil {
		return nil, fs.ErrInvalid
	}
	var newHash func() hash.Hash
	switch len(expected) {
	case sha1.Size:
		newHash = sha1.New
	case sha256.Size:
		newHash = sha256.New
	default:
		return nil, fs.ErrInvalid
	}
	prefix := strings.TrimSuffix(archive.Prefix, "/")
	if archive.Prefix != "" && (!validPath(prefix) || archive.StripTopLevel) {
		return nil, fs.ErrInvalid
	}

	compressed := &io.LimitedReader{R: contextReader{ctx, archive.Body}, N: config.MaxCompressedBytes}
	raw := bufio.NewReader(compressed)
	gzipReader, err := gzip.NewReader(raw)
	if err != nil {
		return nil, err
	}
	defer gzipReader.Close()
	gzipReader.Multistream(false)
	uncompressed := &io.LimitedReader{R: contextReader{ctx, gzipReader}, N: config.MaxUncompressedBytes}
	reader := tar.NewReader(uncompressed)

	t := &tree{
		key:   key{repo: strings.Clone(k.repo), commit: strings.Clone(k.commit)},
		size:  512 + int64(len(k.repo)) + int64(len(k.commit)),
		dirs:  map[string][]scm.Entry{"": nil},
		files: make(map[string][]byte),
	}
	if t.size > config.MaxCacheBytes {
		return nil, fs.ErrInvalid
	}
	b := archiveBuilder{tree: t, config: config, modes: make(map[string]fs.FileMode)}
	sawRoot := false
	for n := 0; ; n++ {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if n >= config.MaxEntries || header.Size < 0 || header.Size > config.MaxEntryBytes || header.Size > uncompressed.N {
			return nil, fs.ErrInvalid
		}
		// Global PAX headers carry metadata only. Tar's reader resolves
		// per-entry PAX and GNU long-name records into the headers below.
		if header.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		name := header.Name
		if header.Typeflag == tar.TypeDir {
			name = strings.TrimSuffix(name, "/")
		}
		if len(name) > 4096 || strings.Count(name, "/") >= 128 || !validPath(name) {
			return nil, fs.ErrInvalid
		}
		if archive.StripTopLevel && prefix == "" {
			prefix, _, _ = strings.Cut(name, "/")
		}
		if prefix != "" {
			if name == prefix && header.Typeflag == tar.TypeDir && !sawRoot {
				sawRoot = true
				continue
			}
			var ok bool
			name, ok = strings.CutPrefix(name, prefix+"/")
			if !ok {
				return nil, fs.ErrInvalid
			}
		}
		if err := b.add(name, header, reader); err != nil {
			return nil, err
		}
	}
	// Consume tar's zero padding and validate the gzip trailer even when tar
	// reached its end marker before gzip reached its own end.
	if err := consumePadding(uncompressed); err != nil {
		return nil, err
	}
	if uncompressed.N == 0 && !atEOF(gzipReader) {
		return nil, fs.ErrInvalid
	}
	if _, err := raw.ReadByte(); err != io.EOF {
		return nil, fs.ErrInvalid
	}
	if compressed.N == 0 && !atEOF(contextReader{ctx, archive.Body}) {
		return nil, fs.ErrInvalid
	}
	digest, err := t.treeID(ctx, "", newHash)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(digest, expected) {
		return nil, fs.ErrInvalid
	}
	return t, nil
}

func atEOF(reader io.Reader) bool {
	var probe [1]byte
	_, err := io.ReadFull(reader, probe[:])
	return err == io.EOF
}

func consumePadding(reader io.Reader) error {
	var buffer [4096]byte
	for {
		n, err := reader.Read(buffer[:])
		for _, b := range buffer[:n] {
			if b != 0 {
				return fs.ErrInvalid
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

type archiveBuilder struct {
	*tree
	config Config
	modes  map[string]fs.FileMode
}

// directoryMode carries an internal marker for a directory inferred from a
// child path, so a later explicit directory header may finalize it once.
const directoryMode = fs.ModeDir | 0o755
const inferredDir = directoryMode | fs.ModeTemporary

func (b *archiveBuilder) add(name string, header *tar.Header, reader io.Reader) error {
	var mode fs.FileMode
	var size int64
	switch header.Typeflag {
	case tar.TypeDir:
		mode = directoryMode
	case tar.TypeReg:
		mode = 0o644
		if header.Mode&0o111 != 0 {
			mode = 0o755
		}
		size = header.Size
	case tar.TypeSymlink:
		mode = fs.ModeSymlink | 0o777
		size = int64(len(header.Linkname))
	default:
		return fs.ErrInvalid
	}
	if size > b.config.MaxEntryBytes || int64(int(size)) != size {
		return fs.ErrInvalid
	}
	if previous, ok := b.modes[name]; ok {
		if previous != inferredDir || mode != directoryMode {
			return fs.ErrInvalid
		}
		b.modes[name] = mode
		return nil
	}
	if err := b.ensureDir(parentDir(name)); err != nil {
		return err
	}
	if err := b.addEntry(name, mode, size); err != nil {
		return err
	}
	switch mode.Type() {
	case fs.ModeDir:
		b.dirs[name] = nil
	case fs.ModeSymlink:
		b.files[name] = []byte(header.Linkname)
	default:
		data := make([]byte, int(size))
		if _, err := io.ReadFull(reader, data); err != nil {
			return err
		}
		b.files[name] = data
	}
	return nil
}

func (b *archiveBuilder) ensureDir(name string) error {
	if name == "" {
		return nil
	}
	if mode, ok := b.modes[name]; ok {
		if !mode.IsDir() {
			return fs.ErrInvalid
		}
		return nil
	}
	if err := b.ensureDir(parentDir(name)); err != nil {
		return err
	}
	if err := b.addEntry(name, inferredDir, 0); err != nil {
		return err
	}
	b.dirs[name] = nil
	return nil
}

func (b *archiveBuilder) addEntry(name string, mode fs.FileMode, size int64) error {
	overhead := 256 + int64(len(name))
	if len(b.modes) >= b.config.MaxEntries || overhead > b.config.MaxCacheBytes-b.size || size > b.config.MaxCacheBytes-b.size-overhead {
		return fs.ErrInvalid
	}
	b.size += overhead + size
	b.modes[name] = mode
	parent := parentDir(name)
	b.dirs[parent] = append(b.dirs[parent], scm.Entry{Name: path.Base(name), Mode: mode &^ fs.ModeTemporary})
	return nil
}

func (t *tree) treeID(ctx context.Context, dir string, newHash func() hash.Hash) ([]byte, error) {
	entries := t.dirs[dir]
	sort.Slice(entries, func(i, j int) bool {
		return treeName(entries[i]) < treeName(entries[j])
	})
	var data []byte
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := path.Join(dir, entry.Name)
		var mode string
		var digest []byte
		switch entry.Mode.Type() {
		case fs.ModeDir:
			mode = "40000"
			var err error
			digest, err = t.treeID(ctx, name, newHash)
			if err != nil {
				return nil, err
			}
		case fs.ModeSymlink:
			mode = "120000"
			digest = objectID(newHash, "blob", t.files[name])
		default:
			mode = "100644"
			if entry.Mode&0o111 != 0 {
				mode = "100755"
			}
			digest = objectID(newHash, "blob", t.files[name])
		}
		data = append(data, mode...)
		data = append(data, ' ')
		data = append(data, entry.Name...)
		data = append(data, 0)
		data = append(data, digest...)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	return objectID(newHash, "tree", data), nil
}

func treeName(entry scm.Entry) string {
	if entry.Mode.IsDir() {
		return entry.Name + "/"
	}
	return entry.Name
}

func objectID(newHash func() hash.Hash, kind string, data []byte) []byte {
	h := newHash()
	fmt.Fprintf(h, "%s %d\x00", kind, len(data))
	h.Write(data)
	return h.Sum(nil)
}
