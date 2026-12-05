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
	"errors"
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

// rejectf describes why an archive was rejected. The reasons reach
// Config.Rejected, so they name repository paths but never archive URLs.
func rejectf(format string, args ...any) error {
	return fmt.Errorf(format+": %w", append(args, fs.ErrInvalid)...)
}

func parse(ctx context.Context, k key, archive Archive, config Config) (*tree, error) {
	expected, err := hex.DecodeString(archive.TreeID)
	if err != nil {
		return nil, rejectf("the commit's tree ID is not hexadecimal")
	}
	var newHash func() hash.Hash
	switch len(expected) {
	case sha1.Size:
		newHash = sha1.New
	case sha256.Size:
		newHash = sha256.New
	default:
		return nil, rejectf("the commit's tree ID is neither SHA-1 nor SHA-256")
	}
	prefix := strings.TrimSuffix(archive.Prefix, "/")
	if archive.Prefix != "" && (!validPath(prefix) || archive.StripTopLevel) {
		return nil, rejectf("invalid archive prefix")
	}

	compressed := &io.LimitedReader{R: contextReader{ctx, archive.Body}, N: config.MaxCompressedBytes}
	raw := bufio.NewReader(compressed)
	gzipReader, err := gzip.NewReader(raw)
	if err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		return nil, fmt.Errorf("reading the archive: %w", err)
	}
	defer gzipReader.Close()
	gzipReader.Multistream(false)
	uncompressed := &io.LimitedReader{R: contextReader{ctx, gzipReader}, N: config.MaxUncompressedBytes}
	reader := tar.NewReader(uncompressed)

	t := &tree{
		key:    key{repo: strings.Clone(k.repo), commit: strings.Clone(k.commit)},
		size:   512 + int64(len(k.repo)) + int64(len(k.commit)),
		dirs:   map[string][]scm.Entry{"": nil},
		files:  make(map[string][]byte),
		absent: make(map[string]struct{}),
	}
	if t.size > config.MaxCacheBytes {
		return nil, rejectf("the archive exceeds the cache of %d bytes", config.MaxCacheBytes)
	}
	b := archiveBuilder{tree: t, config: config, modes: make(map[string]fs.FileMode)}
	sawRoot := false
	for n := 0; ; n++ {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, readError(err, compressed, uncompressed, config)
		}
		switch {
		case n >= config.MaxEntries:
			return nil, rejectf("the archive has more than %d entries", config.MaxEntries)
		case header.Size < 0:
			return nil, rejectf("the archive has an entry of negative size")
		case header.Size > config.MaxEntryBytes:
			return nil, rejectf("an archive entry exceeds %d bytes", config.MaxEntryBytes)
		case header.Size > uncompressed.N:
			return nil, rejectf("the archive exceeds %d bytes uncompressed", config.MaxUncompressedBytes)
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
			return nil, rejectf("the archive has an unsafe or overlong path")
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
				return nil, rejectf("the archive has an entry outside its top-level directory")
			}
		}
		if err := b.add(name, header, reader); err != nil {
			return nil, readError(err, compressed, uncompressed, config)
		}
	}
	// Consume tar's zero padding and validate the gzip trailer even when tar
	// reached its end marker before gzip reached its own end.
	if err := consumePadding(uncompressed); err != nil {
		return nil, readError(err, compressed, uncompressed, config)
	}
	if uncompressed.N == 0 && !atEOF(gzipReader) {
		return nil, rejectf("the archive exceeds %d bytes uncompressed", config.MaxUncompressedBytes)
	}
	if _, err := raw.ReadByte(); err != io.EOF {
		return nil, rejectf("the archive has data after its gzip stream, or exceeds %d bytes compressed", config.MaxCompressedBytes)
	}
	if compressed.N == 0 && !atEOF(contextReader{ctx, archive.Body}) {
		return nil, rejectf("the archive exceeds %d bytes compressed", config.MaxCompressedBytes)
	}
	v := verifier{
		tree: t, ctx: ctx, config: config, newHash: newHash, readTree: archive.ReadTree,
		ids: make(map[string][]byte), entries: len(b.modes),
	}
	if err := v.hash(""); err != nil {
		return nil, err
	}
	if err := v.reconcile("", expected); err != nil {
		return nil, err
	}
	return t, nil
}

// readError explains a failed read of the archive stream. Reaching a size
// limit shows as a truncated stream.
func readError(err error, compressed, uncompressed *io.LimitedReader, config Config) error {
	switch {
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, fs.ErrInvalid):
		return err
	case uncompressed.N == 0:
		return rejectf("the archive exceeds %d bytes uncompressed", config.MaxUncompressedBytes)
	case compressed.N == 0:
		return rejectf("the archive exceeds %d bytes compressed", config.MaxCompressedBytes)
	}
	return fmt.Errorf("reading the archive: %w", err)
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
		return rejectf("the archive entry %q is not a file, directory or symbolic link", name)
	}
	if size > b.config.MaxEntryBytes || int64(int(size)) != size {
		return rejectf("an archive entry exceeds %d bytes", b.config.MaxEntryBytes)
	}
	if previous, ok := b.modes[name]; ok {
		if previous != inferredDir || mode != directoryMode {
			return rejectf("the archive has two entries for %q", name)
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
			return rejectf("the archive has an entry below %q, which is not a directory", name)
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
	if len(b.modes) >= b.config.MaxEntries {
		return rejectf("the archive has more than %d entries", b.config.MaxEntries)
	}
	if overhead > b.config.MaxCacheBytes-b.size || size > b.config.MaxCacheBytes-b.size-overhead {
		return rejectf("the archive exceeds the cache of %d bytes", b.config.MaxCacheBytes)
	}
	b.size += overhead + size
	b.modes[name] = mode
	parent := parentDir(name)
	b.dirs[parent] = append(b.dirs[parent], scm.Entry{Name: path.Base(name), Mode: mode &^ fs.ModeTemporary})
	return nil
}

// maxTreeLookups bounds the ReadTree calls for one archive: the directories
// in which the archive may differ from the commit's tree, and their parents.
const maxTreeLookups = 256

// verifier checks an archive against the commit's root tree ID.
//
// An archive that holds every file of the commit hashes to that ID, which
// needs nothing but the archive. Two things make an honest archive differ.
// A submodule is a gitlink in the tree (mode 160000 with the submodule's
// commit) and an empty directory in the archive. And git archive leaves out
// paths that have the export-ignore attribute. So where a directory of the
// archive does not hash to the tree ID expected for it, the verifier reads
// that tree object with ReadTree, checks that the answer hashes to the ID it
// asked for, and compares the directory with it entry by entry, descending
// only into subdirectories that differ in turn. Every byte the archive
// serves is thus still bound to the root tree ID by Git's own hashes, and
// that ID stays the only trusted input.
type verifier struct {
	*tree
	ctx      context.Context
	config   Config
	newHash  func() hash.Hash
	readTree func(ctx context.Context, id string) ([]TreeEntry, error)
	ids      map[string][]byte // tree IDs of the archive's directories
	lookups  int
	entries  int
}

// hash records the Git tree ID of dir and of every directory below it, as
// the archive's contents give them.
func (v *verifier) hash(dir string) error {
	entries := v.dirs[dir]
	sort.Slice(entries, func(i, j int) bool {
		return treeName(entries[i]) < treeName(entries[j])
	})
	var data []byte
	for _, entry := range entries {
		if err := v.ctx.Err(); err != nil {
			return err
		}
		name := path.Join(dir, entry.Name)
		var mode string
		var digest []byte
		switch entry.Mode.Type() {
		case fs.ModeDir:
			mode = "40000"
			if err := v.hash(name); err != nil {
				return err
			}
			digest = v.ids[name]
		case fs.ModeSymlink:
			mode = "120000"
			digest = objectID(v.newHash, "blob", v.files[name])
		default:
			mode = "100644"
			if entry.Mode&0o111 != 0 {
				mode = "100755"
			}
			digest = objectID(v.newHash, "blob", v.files[name])
		}
		data = append(data, mode...)
		data = append(data, ' ')
		data = append(data, entry.Name...)
		data = append(data, 0)
		data = append(data, digest...)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	v.ids[dir] = objectID(v.newHash, "tree", data)
	return nil
}

// reconcile accepts dir if it hashes to want. Otherwise it compares dir with
// the tree object want and accepts only the differences an honest archive
// has: a submodule held as an empty directory, which becomes the irregular
// entry that providers list for a gitlink, and paths left out of the
// archive, which are from then on read from the wrapped provider.
func (v *verifier) reconcile(dir string, want []byte) error {
	if bytes.Equal(v.ids[dir], want) {
		return nil
	}
	shown := dir
	if dir == "" {
		shown = "."
	}
	if v.readTree == nil {
		return rejectf("the archive's tree %x does not match the commit's tree %x; an archive of a repository with submodules or export-ignore attributes needs Archive.ReadTree", v.ids[""], want)
	}
	if v.lookups >= maxTreeLookups {
		return rejectf("the archive differs from the commit's tree in more than %d directories", maxTreeLookups)
	}
	v.lookups++
	if err := v.ctx.Err(); err != nil {
		return err
	}
	listed, err := v.readTree(v.ctx, hex.EncodeToString(want))
	if err != nil {
		if v.ctx.Err() != nil {
			return v.ctx.Err()
		}
		return fmt.Errorf("reading tree %x of %q: %w", want, shown, err)
	}
	items, err := v.listing(listed, want)
	if err != nil {
		return err
	}
	archived := make(map[string]scm.Entry, len(v.dirs[dir]))
	for _, entry := range v.dirs[dir] {
		archived[entry.Name] = entry
	}
	merged := make([]scm.Entry, 0, len(items))
	for _, item := range items {
		name := path.Join(dir, item.name)
		have, present := archived[item.name]
		delete(archived, item.name)
		switch {
		case item.mode == fs.ModeIrregular:
			if present {
				if !have.Mode.IsDir() || len(v.dirs[name]) != 0 {
					return rejectf("the archive has content at %q, which is a submodule in the commit's tree", name)
				}
				delete(v.dirs, name)
			} else if err := v.account(name); err != nil {
				return err
			}
		case !present:
			if err := v.account(name); err != nil {
				return err
			}
			v.absent[name] = struct{}{}
		case have.Mode != item.mode:
			return rejectf("the archive's %q has another type or mode than in the commit's tree", name)
		case item.mode.IsDir():
			if err := v.reconcile(name, item.id); err != nil {
				return err
			}
		case !bytes.Equal(objectID(v.newHash, "blob", v.files[name]), item.id):
			return rejectf("the archive's %q differs from blob %x in the commit's tree; attributes such as export-subst, ident and eol rewrite archived files", name, item.id)
		}
		merged = append(merged, scm.Entry{Name: item.name, Mode: item.mode})
	}
	if len(archived) != 0 {
		extra := make([]string, 0, len(archived))
		for name := range archived {
			extra = append(extra, name)
		}
		sort.Strings(extra)
		return rejectf("the archive has %q, which the commit's tree does not", path.Join(dir, extra[0]))
	}
	sort.Slice(merged, func(i, j int) bool { return merged[i].Name < merged[j].Name })
	v.dirs[dir] = merged
	return nil
}

// account charges an entry that the tree has and the archive lacks.
func (v *verifier) account(name string) error {
	overhead := 256 + int64(len(name))
	if v.entries >= v.config.MaxEntries {
		return rejectf("the commit's tree has more than %d entries", v.config.MaxEntries)
	}
	if overhead > v.config.MaxCacheBytes-v.size {
		return rejectf("the archive exceeds the cache of %d bytes", v.config.MaxCacheBytes)
	}
	v.entries++
	v.size += overhead
	return nil
}

type listedEntry struct {
	name string
	mode fs.FileMode
	id   []byte
}

// listing validates the entries a provider returned for the tree object
// want, and requires that they hash to want.
func (v *verifier) listing(listed []TreeEntry, want []byte) ([]listedEntry, error) {
	if len(listed) > v.config.MaxEntries {
		return nil, rejectf("tree %x has more than %d entries", want, v.config.MaxEntries)
	}
	type raw struct {
		sortName, mode string
	}
	items := make([]listedEntry, len(listed))
	raws := make([]raw, len(listed))
	order := make([]int, len(listed))
	seen := make(map[string]struct{}, len(listed))
	for i, entry := range listed {
		id, err := hex.DecodeString(entry.ID)
		_, duplicate := seen[entry.Name]
		if err != nil || len(id) != len(want) || duplicate || len(entry.Name) > 4096 ||
			entry.Name == "" || entry.Name == "." || entry.Name == ".." || strings.ContainsAny(entry.Name, "/\x00") {
			return nil, rejectf("the provider returned an invalid listing of tree %x", want)
		}
		seen[entry.Name] = struct{}{}
		gitMode := strings.TrimLeft(entry.Mode, "0")
		sortName := entry.Name
		var mode fs.FileMode
		switch gitMode {
		case "40000":
			mode, sortName = directoryMode, entry.Name+"/"
		case "100644", "100664":
			mode = 0o644
		case "100755":
			mode = 0o755
		case "120000":
			mode = fs.ModeSymlink | 0o777
		case "160000":
			mode = fs.ModeIrregular
		default:
			return nil, rejectf("the provider returned an invalid listing of tree %x", want)
		}
		items[i], raws[i], order[i] = listedEntry{entry.Name, mode, id}, raw{sortName, gitMode}, i
	}
	sort.Slice(order, func(i, j int) bool { return raws[order[i]].sortName < raws[order[j]].sortName })
	var data []byte
	for _, i := range order {
		data = append(data, raws[i].mode...)
		data = append(data, ' ')
		data = append(data, items[i].name...)
		data = append(data, 0)
		data = append(data, items[i].id...)
	}
	if !bytes.Equal(objectID(v.newHash, "tree", data), want) {
		return nil, rejectf("the provider's listing of tree %x does not hash to it", want)
	}
	return items, nil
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
