// Package snapshot optionally accelerates immutable Git reads with verified
// repository archives. By default, all storage is in memory.
package snapshot

import (
	"bytes"
	"container/list"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/Suhaibinator/AgentFS/internal/searchscope"
	"github.com/Suhaibinator/AgentFS/scm"
)

// Archive identifies a tar.gz stream and the trusted root tree object ID of
// the requested commit. Acquire TreeID from pinned Git metadata independently
// of the archive contents. Prefix is the archive's enclosing directory, or
// empty for a rootless archive. StripTopLevel infers a single enclosing
// directory and requires an empty Prefix. The wrapper closes Body.
//
// An honest archive can differ from the commit's tree in three ways. It
// holds a submodule (a gitlink entry, mode 160000) as an empty directory, it
// leaves out paths with the export-ignore attribute, and it rewrites files
// with the export-subst, ident or eol attributes. Where the archive alone
// does not hash to TreeID, the wrapper reads the commit's tree objects and
// checks that each hashes to the ID it is known by, so TreeID stays the only
// trusted input. It then lists a submodule as the adapters do, as an entry
// of mode fs.ModeIrregular, and serves an archived file only if its bytes
// hash to its blob ID in the tree. Any other difference rejects the archive,
// as every difference does without a tree reader.
//
// ReadTreeRecursive returns every entry below the tree id in one call, with
// Name holding the slash-separated path from that tree. It may return only
// part of a large tree, as GitHub does. ReadTree returns the entries of the
// one tree object id. The wrapper calls it for the directories that differ
// and that ReadTreeRecursive did not cover, at most 32 times per archive.
// Set both where the provider has both: an archive that lacks a file in each
// of a hundred directories then costs one request to verify instead of a
// hundred, and one over the limit is still verified.
//
// ReadBlob returns the content of the blob id. The wrapper reads the files
// that the archive left out or rewrote with it, serves only content that
// hashes to id, and keeps that content with the cached archive. It calls
// ReadBlob after Authorize, for as long as it caches the archive. Without
// ReadBlob these files are read by path from the wrapped provider.
type Archive struct {
	Body              io.ReadCloser
	TreeID            string
	Prefix            string
	StripTopLevel     bool
	ReadTree          func(ctx context.Context, id string) ([]TreeEntry, error)
	ReadTreeRecursive func(ctx context.Context, id string) ([]TreeEntry, error)
	ReadBlob          func(ctx context.Context, id string) ([]byte, error)
}

// TreeEntry is an entry of a Git tree object: a name, Git's octal mode
// (100644, 100755, 120000, 40000 for a tree or 160000 for a submodule) and
// the hexadecimal ID of the blob, tree or submodule commit. Name is one path
// component from ReadTree and a path from ReadTreeRecursive.
type TreeEntry struct {
	Name string
	Mode string
	ID   string
}

// Differences describes how a verified archive differs from its commit's
// tree.
type Differences struct {
	// OnDemand counts the files and directories that the commit's tree has
	// and the archive does not serve. Each is read from the provider when a
	// command first needs it: one request for a file with Archive.ReadBlob,
	// and several without.
	OnDemand int
	// Rewritten lists the files among them whose archived bytes are not the
	// commit's blob, as the export-subst, ident and eol attributes cause.
	Rewritten []string
	// TreeRequests counts the ReadTreeRecursive and ReadTree calls that
	// verification made.
	TreeRequests int
}

// Config controls archive loading. FetchArchive must access only the configured
// provider's repository and the supplied immutable commit, using authorized
// host credentials. Authorize must enforce the caller's current repository-wide
// read grant and is called before each lookup, including cache hits. Use one
// wrapper per provider and authorization scope.
//
// Nonpositive limits use defaults of 64 MiB cache, 32 MiB compressed and 64 MiB
// decompressed per archive, 32,768 entries, and 16 MiB per regular file.
//
// Rejected, if set, is called each time a search could not use an archive,
// with the reason: FetchArchive failed, or the archive was malformed, over a
// limit, or did not match the commit's tree. Reads then use the wrapped
// provider, which can cost one request per file, so a host should log or
// count these calls. An archive that is over a limit or does not match its
// tree stays so for a pinned commit. The wrapper remembers the latest 1024
// such commits and does not fetch their archives again: a later search of
// one calls Rejected with the same reason. Rejected is not called for a
// cancelled search, or when the download or a tree read fails with
// scm.ErrRateLimited: the search then fails with that error rather than
// reading file by file, and a later search tries the archive again. It runs
// on the searching goroutine and must not call the wrapper.
//
// Accepted, if set, is called under the same rules, once for each archive
// that was verified and cached although it differs from the commit's tree.
type Config struct {
	// Disk enables reuse of verified snapshots after memory eviction or
	// across wrappers. DiskError reports optional storage failures to the
	// host. It must be concurrency safe and must not call the wrapper.
	Disk                 *DiskScope
	DiskError            func(error)
	FetchArchive         func(ctx context.Context, repo, commit string) (Archive, error)
	Authorize            func(ctx context.Context, repo string) error
	Rejected             func(repo, commit string, reason error)
	Accepted             func(repo, commit string, differences Differences)
	MaxCacheBytes        int64
	MaxCompressedBytes   int64
	MaxUncompressedBytes int64
	MaxEntries           int
	MaxEntryBytes        int64
}

type key struct {
	repo, commit string
}

type tree struct {
	key   key
	size  int64
	dirs  map[string][]scm.TreeEntry // verified entries sorted by name
	files map[string][]byte
	// Trees restored from disk retain only metadata and verified blob ranges.
	disk    *diskItem
	offsets map[string]span
	// blobs holds the blob IDs of the files that the commit's tree has and
	// the archive does not serve, because it left them out or rewrote them.
	// They are read with readBlob and checked against their ID.
	blobs map[string][]byte
	// absent holds the files and directories that the commit's tree has,
	// the archive left out and blobs does not cover. They and the paths
	// below them are read from the wrapped provider.
	absent   map[string]struct{}
	readBlob func(ctx context.Context, id string) ([]byte, error)
	newHash  func() hash.Hash
	// fetched holds the blobs read so far. The provider's mu guards it, and
	// size includes it.
	fetched map[string][]byte
}

// leftOut reports whether name is, or is below, a path the archive left out.
func (t *tree) leftOut(name string) bool {
	for len(t.absent) != 0 && name != "" {
		if _, ok := t.absent[name]; ok {
			return true
		}
		name = parentDir(name)
	}
	return false
}

// maxRejections bounds the commits whose rejection a wrapper remembers.
const maxRejections = 1024

type rejected struct {
	key    key
	reason error
}

// flight is one load of a commit's archive, which other searches of that
// commit wait for. Its fields are set before done is closed.
type flight struct {
	done    chan struct{}
	reason  error // why the archive cannot be used, if it cannot
	aborted bool  // the load stopped early, so a waiter starts its own
}

type provider struct {
	scm.Provider
	config Config
	// load bounds the archives being downloaded and parsed to one.
	// Verifying an archive against tree objects from the network happens
	// outside it.
	load chan struct{}
	// freed tells the holder of load that reserved shrank.
	freed chan struct{}

	mu sync.Mutex
	// used is the size of the cached archives plus reserved, which is the
	// size of the parsed archives that are being verified outside load.
	// used never exceeds MaxCacheBytes.
	used, reserved int64
	lru            list.List
	items          map[key]*list.Element
	flights        map[key]*flight
	rejections     list.List
	rejected       map[key]*list.Element
	// Packs exceeding this wrapper's limits remain usable by other wrappers.
	overLimit map[*diskItem]bool
}

// New wraps a provider for lazy archive loading by recursive searches. Both
// callbacks are required to enable acceleration. Call ReadFile and ReadDir
// with pinned commit IDs. Other provider operations use the underlying provider.
func New(base scm.Provider, config Config) scm.Provider {
	if config.FetchArchive == nil || config.Authorize == nil {
		return base
	}
	if config.MaxCacheBytes <= 0 {
		config.MaxCacheBytes = 64 << 20
	}
	if config.MaxCompressedBytes <= 0 {
		config.MaxCompressedBytes = 32 << 20
	}
	if config.MaxUncompressedBytes <= 0 {
		config.MaxUncompressedBytes = 64 << 20
	}
	if config.MaxEntries <= 0 {
		config.MaxEntries = 32768
	}
	if config.MaxEntryBytes <= 0 {
		config.MaxEntryBytes = 16 << 20
	}
	return &provider{
		Provider: base,
		config:   config,
		load:     make(chan struct{}, 1),
		freed:    make(chan struct{}, 1),
		items:    make(map[key]*list.Element),
		flights:  make(map[key]*flight),
		rejected: make(map[key]*list.Element),
	}
}

func (p *provider) check(ctx context.Context, repo string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := p.config.Authorize(ctx, repo); err != nil {
		return err
	}
	return ctx.Err()
}

func (p *provider) PublishAuthor(repo string) (string, string, bool) {
	if authors, ok := p.Provider.(scm.AuthorProvider); ok {
		return authors.PublishAuthor(repo)
	}
	return "", "", false
}

// Forge exposes the wrapped provider's optional Forge capability. Forge
// operations are not cached and keep the wrapped provider's authorization.
func (p *provider) Forge() (scm.Forge, bool) { return scm.AsForge(p.Provider) }

// Tags forwards to the wrapped provider, which applies its own access policy.
func (p *provider) Tags(ctx context.Context, repo string) ([]scm.Tag, error) {
	return scm.ListTags(ctx, p.Provider, repo)
}

// PrepareSearch attempts to warm the cache. Download and verification failures
// leave the underlying pinned reads available, and are reported to
// Config.Rejected.
func (p *provider) PrepareSearch(ctx context.Context, repo, commit string) error {
	if err := p.check(ctx, repo); err != nil {
		return err
	}
	k := key{repo: repo, commit: commit}
	for {
		p.mu.Lock()
		if t := p.cached(k); t != nil {
			p.mu.Unlock()
			if t.disk != nil {
				if err := t.disk.pin(ctx); err != nil {
					p.diskFailure(ctx, t.disk, err)
					if err := ctx.Err(); err != nil {
						return err
					}
					if t.disk.removed.Load() {
						continue
					}
				}
			}
			return nil
		}
		if elem := p.rejected[k]; elem != nil {
			p.rejections.MoveToFront(elem)
			reason := elem.Value.(rejected).reason
			p.mu.Unlock()
			p.reject(k, reason)
			return nil
		}
		// One search loads a commit's archive and the others wait for it.
		f := p.flights[k]
		if f == nil {
			f = &flight{done: make(chan struct{}), aborted: true}
			p.flights[k] = f
			p.mu.Unlock()
			return p.fly(ctx, k, f)
		}
		p.mu.Unlock()
		select {
		case <-f.done:
		case <-ctx.Done():
			return ctx.Err()
		}
		if err := p.check(ctx, repo); err != nil {
			return err
		}
		// A waiting search must acquire its own disk pin. The first
		// search may release its descriptor as soon as it returns.
		if f.aborted || f.reason == nil && p.config.Disk != nil {
			continue
		}
		if f.reason != nil {
			p.reject(k, f.reason)
		}
		return nil
	}
}

func (p *provider) reject(k key, reason error) {
	if p.config.Rejected != nil {
		p.config.Rejected(k.repo, k.commit, reason)
	}
}

// fly loads the archive of k as f and wakes the searches that wait for it.
func (p *provider) fly(ctx context.Context, k key, f *flight) error {
	defer func() {
		p.mu.Lock()
		delete(p.flights, k)
		p.mu.Unlock()
		close(f.done)
	}()
	if scope := p.config.Disk; scope != nil && scope.cache != nil {
		// Independent wrappers may validate a warm manifest in parallel.
		// Only a miss needs exclusive ownership of a download.
		if p.restoreTree(ctx, k) != nil {
			f.aborted = false
			return nil
		}
		release, err := scope.cache.fill(ctx, scope.name(k))
		if err != nil {
			return err
		}
		defer release()
		if err := p.check(ctx, k.repo); err != nil {
			return err
		}
		if p.get(ctx, k) != nil {
			f.aborted = false
			return nil
		}
	}
	reason, err := p.loadArchive(ctx, k)
	if err != nil {
		return err
	}
	f.reason, f.aborted = reason, false
	if reason != nil {
		p.reject(k, reason)
	}
	return nil
}

// loadArchive fetches, verifies and caches the archive of k. It returns why
// the archive cannot be used as reason, and a cancelled or unauthorized
// search as err.
//
// One archive at a time is downloaded and parsed, under p.load. A parsed
// archive that does not hash to the commit's tree is then verified against
// tree objects from the network. That can take seconds, so it happens
// outside p.load, where it does not hold up searches of other repositories,
// with the archive's size reserved in the cache.
func (p *provider) loadArchive(ctx context.Context, k key) (reason, err error) {
	select {
	case p.load <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	loading := true
	unlock := func() {
		if loading {
			loading = false
			<-p.load
		}
	}
	defer unlock()
	if err := p.check(ctx, k.repo); err != nil {
		return nil, err
	}
	archive, err := p.config.FetchArchive(ctx, k.repo, k.commit)
	var v *verifier
	switch {
	case err != nil:
		err = fmt.Errorf("fetching the archive: %w", err)
	case archive.Body == nil:
		err = errors.New("the provider returned no archive")
	default:
		v, err = parse(ctx, k, archive, p.config)
	}
	if archive.Body != nil {
		archive.Body.Close()
	}
	var reserved int64
	if err == nil {
		// The holder of p.load waits while the archives that are being
		// verified leave no room for this one.
		for !p.reserve(v.size) {
			select {
			case <-p.freed:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		reserved = v.size
		if !v.matches() {
			unlock()
			err = v.reconcile()
		}
	}
	switch {
	case errors.Is(err, scm.ErrRateLimited):
		// A rate limit on the download, the tree listing or a tree read
		// is transient, so it is not remembered as a rejection. The search
		// fails with it: reading file by file instead would send many more
		// requests to a host that asked for fewer.
		p.release(reserved)
		return nil, err
	case ctx.Err() != nil:
		p.release(reserved)
		return nil, ctx.Err()
	case err != nil:
		p.release(reserved)
		if errors.As(err, new(*rejection)) {
			p.remember(k, err)
		}
		return err, nil
	}
	if p.config.Disk != nil {
		if err := p.check(ctx, k.repo); err != nil {
			p.release(reserved)
			return nil, err
		}
		if len(v.blobs) == 0 {
			p.persist(ctx, v.tree)
		}
		if ctx.Err() != nil {
			p.release(reserved)
			return nil, ctx.Err()
		}
	}
	if !p.put(v.tree, reserved) {
		// Verification added the tree's paths to the archive, and other
		// archives took the room for them meanwhile.
		return errors.New("the archive cache is full of archives that are being verified"), nil
	}
	if differences := v.differences(); differences != nil && p.config.Accepted != nil {
		p.config.Accepted(k.repo, k.commit, *differences)
	}
	return nil, nil
}

// remember keeps a rejection that holds for every download of the archive.
func (p *provider) remember(k key, reason error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.rejected[k] != nil {
		return
	}
	for p.rejections.Len() >= maxRejections {
		delete(p.rejected, p.rejections.Remove(p.rejections.Back()).(rejected).key)
	}
	k = key{repo: strings.Clone(k.repo), commit: strings.Clone(k.commit)}
	p.rejected[k] = p.rejections.PushFront(rejected{key: k, reason: reason})
}

// archivedDir returns an immutable listing. A miss delegates to the wrapped
// provider only if the archive or this part of it is unavailable.
func (p *provider) archivedDir(ctx context.Context, repo, commit, dir string) ([]scm.TreeEntry, bool, error) {
	if err := p.check(ctx, repo); err != nil {
		return nil, false, err
	}
	if archived := p.get(ctx, key{repo: repo, commit: commit}); archived != nil {
		if dir != "" && !validPath(dir) {
			return nil, false, fs.ErrInvalid
		}
		if entries, ok := archived.dirs[dir]; ok {
			return entries, true, nil
		}
		if !archived.leftOut(dir) {
			return nil, false, fs.ErrNotExist
		}
	}
	return nil, false, nil
}

func (p *provider) ReadDir(ctx context.Context, repo, commit, dir string) ([]scm.Entry, error) {
	entries, ok, err := p.archivedDir(ctx, repo, commit, dir)
	if err != nil || ok {
		return scm.DirEntries(entries), err
	}
	return p.Provider.ReadDir(ctx, repo, commit, dir)
}

func (p *provider) ListTree(ctx context.Context, repo, commit, dir string) ([]scm.TreeEntry, error) {
	entries, ok, err := p.archivedDir(ctx, repo, commit, dir)
	if err != nil || ok {
		return slices.Clone(entries), err
	}
	return scm.ListTree(ctx, p.Provider, repo, commit, dir)
}

// LookupEntry searches the verified listing without cloning the directory.
func (p *provider) LookupEntry(ctx context.Context, repo, commit, dir, name string) (scm.Entry, bool, error) {
	entries, ok, err := p.archivedDir(ctx, repo, commit, dir)
	if err != nil {
		return scm.Entry{}, false, err
	}
	if !ok {
		return scm.LookupEntry(ctx, p.Provider, repo, commit, dir, name)
	}
	i, found := slices.BinarySearchFunc(entries, name, func(e scm.TreeEntry, name string) int {
		return strings.Compare(e.Name, name)
	})
	if !found {
		return scm.Entry{}, false, nil
	}
	return entries[i].Entry(), true, nil
}

func (p *provider) ReadFile(ctx context.Context, repo, commit, name string) ([]byte, error) {
	return p.readFile(ctx, repo, commit, name, nil)
}

// ReadFileForSearch can return an empty file for a definite literal miss.
func (p *provider) ReadFileForSearch(ctx context.Context, repo, commit, name string, literal searchscope.Literal) ([]byte, error) {
	return p.readFile(ctx, repo, commit, name, literal)
}

func (p *provider) readFile(ctx context.Context, repo, commit, name string, literal searchscope.Literal) ([]byte, error) {
	if err := p.check(ctx, repo); err != nil {
		return nil, err
	}
	if archived := p.get(ctx, key{repo: repo, commit: commit}); archived != nil {
		if name == "" || !validPath(name) {
			return nil, fs.ErrInvalid
		}
		if part, ok := archived.offsets[name]; ok {
			data, err := archived.disk.read(ctx, part)
			if err == nil {
				return data, nil
			}
			p.diskFailure(ctx, archived.disk, err)
			if err := p.check(ctx, repo); err != nil {
				return nil, err
			}
			return p.Provider.ReadFile(ctx, repo, commit, name)
		}
		if data, ok := archived.files[name]; ok {
			if literal.Excludes(data) {
				return nil, ctx.Err()
			}
			return bytes.Clone(data), nil
		}
		if id, ok := archived.blobs[name]; ok {
			return p.blob(ctx, archived, name, id)
		}
		if !archived.leftOut(name) {
			return nil, fs.ErrNotExist
		}
	}
	return p.Provider.ReadFile(ctx, repo, commit, name)
}

// blob reads a file that the archive does not serve by its blob ID in the
// commit's tree, and returns only content that hashes to that ID.
func (p *provider) blob(ctx context.Context, t *tree, name string, id []byte) ([]byte, error) {
	p.mu.Lock()
	data, ok := t.fetched[name]
	p.mu.Unlock()
	if ok {
		return bytes.Clone(data), nil
	}
	data, err := t.readBlob(ctx, hex.EncodeToString(id))
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, fmt.Errorf("reading blob %x of %q: %w", id, name, err)
	}
	if !bytes.Equal(objectID(t.newHash, "blob", data), id) {
		return nil, fmt.Errorf("the provider's content for blob %x of %q does not hash to it", id, name)
	}
	if p.config.Disk != nil {
		if err := p.check(ctx, t.key.repo); err != nil {
			return nil, err
		}
	}
	if p.keep(t, name, bytes.Clone(data)) {
		p.persist(ctx, t)
	}
	return data, nil
}

// keep adds a verified blob to a cached archive, if there is room for it.
func (p *provider) keep(t *tree, name string, data []byte) bool {
	size := int64(len(data))
	p.mu.Lock()
	defer p.mu.Unlock()
	elem := p.items[t.key]
	if elem == nil || elem.Value.(*tree) != t {
		return false
	}
	if _, kept := t.fetched[name]; kept || size > p.config.MaxEntryBytes || size > p.config.MaxCacheBytes-p.reserved-t.size {
		return false
	}
	// The archive is now the most recently used, so this evicts others.
	p.lru.MoveToFront(elem)
	p.evict(size)
	t.fetched[name] = data
	t.size += size
	p.used += size
	// Once complete, no goroutine can add another entry to fetched.
	return len(t.fetched) == len(t.blobs)
}

func (p *provider) get(ctx context.Context, k key) *tree {
	p.mu.Lock()
	t := p.cached(k)
	p.mu.Unlock()
	if t != nil {
		return t
	}
	return p.restoreTree(ctx, k)
}

// cached requires p.mu. A disk eviction invalidates references held by
// other providers without calling into them under the disk lock.
func (p *provider) cached(k key) *tree {
	elem := p.items[k]
	if elem == nil {
		return nil
	}
	t := elem.Value.(*tree)
	if t.disk != nil && t.disk.removed.Load() {
		p.lru.Remove(elem)
		delete(p.items, k)
		p.used -= t.size
		return nil
	}
	p.lru.MoveToFront(elem)
	return t
}

// evict drops the least recently used archives until size more bytes fit.
// The caller holds mu and has checked that size fits beside the
// reservations and the archives it wants to keep.
func (p *provider) evict(size int64) {
	for size > p.config.MaxCacheBytes-p.used {
		old := p.lru.Remove(p.lru.Back()).(*tree)
		delete(p.items, old.key)
		p.used -= old.size
	}
}

// reserve sets size bytes of the cache aside for a parsed archive, unless
// the other reservations leave no room for it.
func (p *provider) reserve(size int64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if size > p.config.MaxCacheBytes-p.reserved {
		return false
	}
	p.evict(size)
	p.used += size
	p.reserved += size
	return true
}

// release returns a reservation.
func (p *provider) release(size int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.used -= size
	p.reserved -= size
	p.wake()
}

// wake tells the holder of load, if it waits for room, to look again.
func (p *provider) wake() {
	select {
	case p.freed <- struct{}{}:
	default:
	}
}

// put caches a verified archive in place of its reservation. It reports
// false, with the reservation released, if the archive outgrew the
// reservation and the other reservations leave no room for it.
func (p *provider) put(t *tree, reserved int64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.used -= reserved
	p.reserved -= reserved
	p.wake()
	if p.cached(t.key) != nil {
		return true
	}
	if t.size > p.config.MaxCacheBytes-p.reserved {
		return false
	}
	p.evict(t.size)
	p.items[t.key] = p.lru.PushFront(t)
	p.used += t.size
	return true
}

func validPath(name string) bool {
	return name != "." && fs.ValidPath(name) && !strings.ContainsRune(name, 0)
}

func parentDir(name string) string {
	dir := path.Dir(name)
	if dir == "." {
		return ""
	}
	return dir
}
