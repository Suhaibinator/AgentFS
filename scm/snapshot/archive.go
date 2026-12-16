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

// rejection is a reason to reject an archive that holds for every download
// of it: the archive is over a limit or does not match the commit's tree.
// The wrapper remembers these. A failed download or tree lookup is not one.
type rejection struct{ reason string }

func (r *rejection) Error() string        { return r.reason + ": " + fs.ErrInvalid.Error() }
func (r *rejection) Is(target error) bool { return target == fs.ErrInvalid }

// rejectf describes why an archive was rejected. The reasons reach
// Config.Rejected, so they name repository paths but never archive URLs.
func rejectf(format string, args ...any) error {
	return &rejection{fmt.Sprintf(format, args...)}
}

// parse reads an archive into memory and hashes it. The archive is not
// verified until it matches the commit's tree or is reconciled with it.
func parse(ctx context.Context, k key, archive Archive, config Config) (*verifier, error) {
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
		dirs:   map[string][]scm.TreeEntry{"": nil},
		files:  make(map[string][]byte),
		blobs:  make(map[string][]byte),
		absent: make(map[string]struct{}),

		readBlob: archive.ReadBlob,
		newHash:  newHash,
		fetched:  make(map[string][]byte),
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
	v := &verifier{
		tree: t, ctx: ctx, config: config, want: expected,
		readTree: archive.ReadTree, readTrees: archive.ReadTreeRecursive,
		ids: make(map[string][]byte), trees: make(map[string][]listedEntry), entries: len(b.modes),
	}
	if err := v.hash(""); err != nil {
		return nil, err
	}
	return v, nil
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
				return rejectf("the archive has data after its end marker")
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

// Charge each entry for its bookkeeping and the retained Git object ID
// (a string header and up to 64 hexadecimal digits).
func entryOverhead(name string) int64 { return 256 + 16 + 64 + int64(len(name)) }

func (b *archiveBuilder) addEntry(name string, mode fs.FileMode, size int64) error {
	overhead := entryOverhead(name)
	if len(b.modes) >= b.config.MaxEntries {
		return rejectf("the archive has more than %d entries", b.config.MaxEntries)
	}
	if overhead > b.config.MaxCacheBytes-b.size || size > b.config.MaxCacheBytes-b.size-overhead {
		return rejectf("the archive exceeds the cache of %d bytes", b.config.MaxCacheBytes)
	}
	b.size += overhead + size
	b.modes[name] = mode
	parent := parentDir(name)
	b.dirs[parent] = append(b.dirs[parent], scm.TreeEntry{Name: path.Base(name), Mode: mode &^ fs.ModeTemporary})
	return nil
}

// maxTreeReads bounds the ReadTree calls for one archive. One
// ReadTreeRecursive call covers every directory of all but very large
// repositories, so these serve the directories that differ where the
// provider has no such call or cut its answer short. At 100 to 200 ms a
// call, the bound keeps verification well within a command's time limit.
const maxTreeReads = 32

// maxRewritten bounds the archived files that may differ from their blobs.
// The export-subst, ident and eol attributes rewrite a few files of an
// honest archive. An archive that differs in more is not worth keeping.
const maxRewritten = 256

// verifier checks an archive against the commit's root tree ID.
//
// An archive that holds every file of the commit hashes to that ID, which
// needs nothing but the archive. Three things make an honest archive differ.
// A submodule is a gitlink in the tree (mode 160000 with the submodule's
// commit) and an empty directory in the archive. git archive leaves out
// paths that have the export-ignore attribute. And it rewrites files that
// have the export-subst, ident or eol attributes.
//
// So where a directory of the archive does not hash to the tree ID expected
// for it, the verifier compares it entry by entry with that tree object,
// descending only into subdirectories that differ in turn. It trusts a tree
// object only for the ID that its entries hash to, whether the provider
// returned it alone or in a listing of the whole tree, and it follows only
// IDs that a trusted tree names, starting from the root tree ID. An archived
// file is served only if it hashes to the blob ID that its tree names. Every
// byte the archive serves is thus bound to the root tree ID by Git's own
// hashes, and that ID stays the only trusted input.
type verifier struct {
	*tree
	ctx       context.Context
	config    Config
	want      []byte // the commit's root tree ID
	readTree  func(ctx context.Context, id string) ([]TreeEntry, error)
	readTrees func(ctx context.Context, id string) ([]TreeEntry, error)
	ids       map[string][]byte        // tree IDs of the archive's directories
	trees     map[string][]listedEntry // tree objects by ID, each checked against it
	listErr   error                    // why readTrees failed, if it did
	reads     int                      // readTree calls
	requests  int                      // readTree and readTrees calls
	entries   int
	rewritten []string
	differs   bool
}

// hash records the Git tree ID of dir and of every directory below it, as
// the archive's contents give them.
func (v *verifier) hash(dir string) error {
	entries := v.dirs[dir]
	sort.Slice(entries, func(i, j int) bool {
		return treeName(entries[i]) < treeName(entries[j])
	})
	var data []byte
	for i, entry := range entries {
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
		entries[i].OID = hex.EncodeToString(digest)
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

// matches reports whether the archive alone hashes to the commit's tree.
func (v *verifier) matches() bool { return bytes.Equal(v.ids[""], v.want) }

// reconcile verifies an archive that does not match the commit's tree
// against that tree's objects, which it reads from the provider.
func (v *verifier) reconcile() error {
	v.differs = true
	return v.reconcileDir("", v.want)
}

// differences describes a reconciled archive, and is nil for one that
// matched the commit's tree.
func (v *verifier) differences() *Differences {
	if !v.differs {
		return nil
	}
	return &Differences{OnDemand: len(v.blobs) + len(v.absent), Rewritten: v.rewritten, TreeRequests: v.requests}
}

// reconcileDir accepts dir if it hashes to want. Otherwise it compares dir
// with the tree object want and accepts only the differences an honest
// archive has: a submodule held as an empty directory, which becomes the
// irregular entry that providers list for a gitlink; paths left out of the
// archive; and a few files whose bytes are not their blob's, which the
// archive then does not serve.
func (v *verifier) reconcileDir(dir string, want []byte) error {
	if bytes.Equal(v.ids[dir], want) {
		return nil
	}
	items, err := v.object(dir, want)
	if err != nil {
		return err
	}
	archived := make(map[string]scm.TreeEntry, len(v.dirs[dir]))
	for _, entry := range v.dirs[dir] {
		archived[entry.Name] = entry
	}
	merged := make([]scm.TreeEntry, 0, len(items))
	for _, item := range items {
		name := path.Join(dir, item.name)
		entry := item.treeEntry()
		have, present := archived[item.name]
		delete(archived, item.name)
		switch {
		case item.gitlink:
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
			v.add(name, item)
		case item.mode == fs.ModeIrregular && !have.Mode.IsRegular(), item.mode != fs.ModeIrregular && have.Mode != item.mode:
			return rejectf("the archive's %q has another type or mode than in the commit's tree", name)
		case item.mode.IsDir():
			if err := v.reconcileDir(name, item.id); err != nil {
				return err
			}
		case have.OID != entry.OID:
			// The archive's bytes are not the commit's, so they are not
			// served. The file is read by its blob ID instead.
			if item.mode.Type() == fs.ModeSymlink {
				return rejectf("the archive's symbolic link %q differs from blob %x in the commit's tree", name, item.id)
			}
			v.rewritten = append(v.rewritten, name)
			if len(v.rewritten) > maxRewritten {
				return rejectf("more than %d archived files differ from their blobs in the commit's tree, such as %q; attributes such as export-subst, ident and eol rewrite archived files",
					maxRewritten, v.rewritten[:min(3, len(v.rewritten))])
			}
			v.size -= int64(len(v.files[name]))
			delete(v.files, name)
			v.onDemand(name, item.id)
		}
		merged = append(merged, entry)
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

// object returns the entries of the tree object id, which the commit's tree
// names for dir.
func (v *verifier) object(dir string, id []byte) ([]listedEntry, error) {
	if v.readTree == nil && v.readTrees == nil {
		return nil, rejectf("the archive's tree %x does not match the commit's tree %x; an archive of a repository with submodules or export attributes needs Archive.ReadTree or Archive.ReadTreeRecursive", v.ids[""], v.want)
	}
	// The root is the first tree to differ, and the only one to list from.
	if dir == "" && v.readTrees != nil {
		if err := v.list(id); err != nil {
			return nil, err
		}
	}
	if items, ok := v.trees[string(id)]; ok {
		return items, nil
	}
	shown := dir
	if dir == "" {
		shown = "."
	}
	switch {
	case v.readTree == nil && v.listErr != nil:
		return nil, fmt.Errorf("listing the commit's tree %x: %w", v.want, v.listErr)
	case v.readTree == nil:
		return nil, rejectf("the provider's listing of the commit's tree lacks tree %x of %q, which needs Archive.ReadTree", id, shown)
	case v.reads >= maxTreeReads && v.listErr != nil:
		return nil, fmt.Errorf("the archive differs from the commit's tree in more than %d directories, and listing that tree in one request failed: %w", maxTreeReads, v.listErr)
	case v.reads >= maxTreeReads:
		return nil, rejectf("the archive differs from the commit's tree in more than %d directories that the provider did not list in one request", maxTreeReads)
	}
	v.reads++
	v.requests++
	if err := v.ctx.Err(); err != nil {
		return nil, err
	}
	listed, err := v.readTree(v.ctx, hex.EncodeToString(id))
	if err != nil {
		if v.ctx.Err() != nil {
			return nil, v.ctx.Err()
		}
		return nil, fmt.Errorf("reading tree %x of %q: %w", id, shown, err)
	}
	items, err := v.listing(listed, id)
	if err != nil {
		return nil, err
	}
	v.trees[string(id)] = items
	return items, nil
}

// list reads the tree root and every tree below it in one request. It keeps
// each tree object whose entries hash to the ID that the listing gives for
// it, and drops the others without a word: a tree object is trusted for what
// its entries hash to, not for where the listing put it, and reconcileDir
// looks up only IDs that a trusted tree names. So the paths of the listing
// need no checks of their own. The directories that a partial listing does
// not hold, or holds in part, fail the check and are read one by one.
func (v *verifier) list(root []byte) error {
	v.requests++
	listed, err := v.readTrees(v.ctx, hex.EncodeToString(root))
	if v.ctx.Err() != nil {
		return v.ctx.Err()
	}
	if errors.Is(err, scm.ErrRateLimited) {
		// Reading the trees one by one would only send more requests.
		return err
	}
	if err != nil {
		v.listErr = err
		return nil
	}
	children := make(map[string][]TreeEntry)
	ids := map[string]string{"": hex.EncodeToString(root)}
	for _, entry := range listed {
		dir := parentDir(entry.Name)
		children[dir] = append(children[dir], TreeEntry{Name: path.Base(entry.Name), Mode: entry.Mode, ID: entry.ID})
		if strings.TrimLeft(entry.Mode, "0") == "40000" {
			ids[entry.Name] = entry.ID
		}
	}
	for dir, id := range ids {
		if err := v.ctx.Err(); err != nil {
			return err
		}
		want, err := hex.DecodeString(id)
		if err != nil || len(want) != len(root) {
			continue
		}
		if _, known := v.trees[string(want)]; known {
			continue
		}
		if items, err := v.listing(children[dir], want); err == nil {
			v.trees[string(want)] = items
		}
	}
	return nil
}

// add records name, which the commit's tree has and the archive left out,
// so that it is read from the provider on demand. A directory is listed from
// the tree objects known so far, with its files read by blob ID, if all of it
// is known and fits the limits. Otherwise it is read through the wrapped
// provider as a whole, which costs no request now.
func (v *verifier) add(name string, item listedEntry) {
	if !item.mode.IsDir() {
		v.onDemand(name, item.id)
		return
	}
	entries, size := v.config.MaxEntries-v.entries, v.config.MaxCacheBytes-v.size
	if !v.fits(name, item.id, &entries, &size) {
		v.absent[name] = struct{}{}
		return
	}
	v.expand(name, item.id)
}

// fits reports whether the directory dir, with the tree object id, can be
// listed from the tree objects known so far within the remaining limits.
// It stops at the limits, so a tree that names one subtree many times over
// costs no more to measure than one that fits.
func (v *verifier) fits(dir string, id []byte, entries *int, size *int64) bool {
	items, known := v.trees[string(id)]
	if !known || strings.Count(dir, "/") >= 127 {
		return false
	}
	for _, item := range items {
		name := dir + "/" + item.name
		*entries--
		*size -= entryOverhead(name)
		if len(name) > 4096 || *entries < 0 || *size < 0 {
			return false
		}
		if item.mode.IsDir() && !v.fits(name, item.id, entries, size) {
			return false
		}
	}
	return true
}

// expand lists the left-out directory dir from tree objects that fits found.
func (v *verifier) expand(dir string, id []byte) {
	items := v.trees[string(id)]
	entries := make([]scm.TreeEntry, 0, len(items))
	for _, item := range items {
		name := dir + "/" + item.name
		v.entries++
		v.size += entryOverhead(name)
		switch {
		case item.gitlink:
		case item.mode.IsDir():
			v.expand(name, item.id)
		default:
			v.onDemand(name, item.id)
		}
		entries = append(entries, item.treeEntry())
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	v.dirs[dir] = entries
}

// onDemand records a file that the archive does not serve: by its blob ID
// if the provider reads blobs, or else for a read by path.
func (v *verifier) onDemand(name string, id []byte) {
	if v.readBlob != nil {
		v.blobs[name] = id
		return
	}
	v.absent[name] = struct{}{}
}

// account charges an entry that the tree has and the archive lacks.
func (v *verifier) account(name string) error {
	overhead := entryOverhead(name)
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
	// mode is the mode that the adapters list for the entry.
	mode    fs.FileMode
	id      []byte
	gitlink bool
}

func (item listedEntry) treeEntry() scm.TreeEntry {
	return scm.TreeEntry{Name: item.name, Mode: item.mode, OID: hex.EncodeToString(item.id)}
}

// listing validates the entries a provider returned for the tree object
// want, and requires that they hash to want.
func (v *verifier) listing(listed []TreeEntry, want []byte) ([]listedEntry, error) {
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
			scm.ValidateEntryName(entry.Name) != nil {
			return nil, rejectf("the provider returned an invalid listing of tree %x", want)
		}
		seen[entry.Name] = struct{}{}
		gitMode := strings.TrimLeft(entry.Mode, "0")
		item := listedEntry{name: entry.Name, id: id}
		sortName := entry.Name
		// The modes are those the GitHub adapter lists, so that a path
		// looks the same with and without the archive. It lists a mode
		// other than these four as irregular, as it does a submodule. Git
		// wrote 100664 in the past and still reads it.
		switch gitMode {
		case "40000":
			item.mode, sortName = directoryMode, entry.Name+"/"
		case "100644":
			item.mode = 0o644
		case "100755":
			item.mode = 0o755
		case "120000":
			item.mode = fs.ModeSymlink | 0o777
		case "100664":
			item.mode = fs.ModeIrregular
		case "160000":
			item.mode, item.gitlink = fs.ModeIrregular, true
		default:
			return nil, rejectf("the provider returned an invalid listing of tree %x", want)
		}
		items[i], raws[i], order[i] = item, raw{sortName, gitMode}, i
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

func treeName(entry scm.TreeEntry) string {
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
