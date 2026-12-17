package snapshot

import (
	"container/list"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/Suhaibinator/AgentFS/internal/searchscope"
)

// DiskCache stores verified upstream snapshots in a host-private directory.
// Share one instance across providers and sessions in a process. The host
// must give it exclusive ownership of its directory until Close. The cache
// contains repository contents, so never mount it into an agent workspace.
type DiskCache struct {
	root     *os.Root
	maxBytes int64

	mu      sync.Mutex
	closed  bool
	used    int64 // includes reservations for writes in progress
	lru     list.List
	items   map[string]*diskItem
	filling map[string]chan struct{}
}

// DiskScope binds a cache to the host's security domain and provider
// instance. Create one with DiskCache.Scope.
type DiskScope struct {
	cache            *DiskCache
	domain, provider string
}

// Scope separates tenants and provider instances even when they use the
// same repository names and commit IDs. Use stable, non-secret identifiers.
func (d *DiskCache) Scope(domain, provider string) (*DiskScope, error) {
	if d == nil || d.root == nil || domain == "" || provider == "" {
		return nil, fs.ErrInvalid
	}
	return &DiskScope{cache: d, domain: domain, provider: provider}, nil
}

func (s *DiskScope) name(k key) string {
	h := sha256.New()
	for _, part := range []string{s.domain, s.provider, k.repo, k.commit} {
		fmt.Fprintf(h, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(h.Sum(nil)) + ".pack"
}

type diskItem struct {
	cache   *DiskCache
	name    string
	size    int64
	removed atomic.Bool

	// Guarded by cache.mu. A search holds one reference to the open
	// descriptor for the entire walk, including across an external unlink.
	element *list.Element
	file    *os.File
	refs    int
}

// NewDiskCache opens or creates a private subdirectory beneath dir. maxBytes
// bounds the total file sizes, including metadata and in-progress writes.
// Keep using snapshot.New without a Disk if this optional setup fails.
func NewDiskCache(dir string, maxBytes int64) (*DiskCache, error) {
	if dir == "" || maxBytes <= 0 {
		return nil, fs.ErrInvalid
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	parent, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	const sub = "agentfs-snapshots-v1"
	if err := parent.Mkdir(sub, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	info, err := parent.Lstat(sub)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, fs.ErrPermission
	}
	root, err := parent.OpenRoot(sub)
	if err != nil {
		return nil, err
	}
	d := &DiskCache{root: root, maxBytes: maxBytes, items: make(map[string]*diskItem), filling: make(map[string]chan struct{})}
	if err := d.restore(); err != nil {
		root.Close()
		return nil, err
	}
	return d, nil
}

func (d *DiskCache) restore() error {
	entries, err := fs.ReadDir(d.root.FS(), ".")
	if err != nil {
		return err
	}
	var files []fs.FileInfo
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".fill-") && e.Type().IsRegular() {
			if err := d.root.Remove(name); err != nil {
				return err
			}
			continue
		}
		hash, ok := strings.CutSuffix(name, ".pack")
		if !ok || len(hash) != 2*sha256.Size || !e.Type().IsRegular() {
			continue
		}
		if _, err := hex.DecodeString(hash); err != nil {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		files = append(files, info)
	}
	slices.SortFunc(files, func(a, b fs.FileInfo) int { return a.ModTime().Compare(b.ModTime()) })
	for _, info := range files {
		if info.Size() > d.maxBytes {
			if err := d.root.Remove(info.Name()); err != nil {
				return err
			}
			continue
		}
		if err := d.reserve(info.Size()); err != nil {
			return err
		}
		d.add(info.Name(), info.Size())
	}
	return nil
}

// Close releases the directory handle. Call it after the last user of all
// scopes is done. Committed snapshots survive closing and reopening.
func (d *DiskCache) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	d.closed = true
	for _, item := range d.items {
		item.removed.Store(true)
	}
	return d.root.Close()
}

// fill serializes downloads of the same snapshot across provider wrappers.
// Waiters retry the disk lookup using their own grants. No caller receives
// another caller's credentials, callbacks, cancellation or errors.
func (d *DiskCache) fill(ctx context.Context, name string) (func(), error) {
	for {
		d.mu.Lock()
		wait := d.filling[name]
		if wait == nil {
			d.filling[name] = make(chan struct{})
			d.mu.Unlock()
			return func() {
				d.mu.Lock()
				close(d.filling[name])
				delete(d.filling, name)
				d.mu.Unlock()
			}, nil
		}
		d.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-wait:
		}
	}
}

// reserve and add are called with d.mu held or during construction.
func (d *DiskCache) reserve(n int64) error {
	if d.closed {
		return fs.ErrClosed
	}
	if n > d.maxBytes {
		return errors.New("snapshot exceeds disk budget")
	}
	for e := d.lru.Back(); n > d.maxBytes-d.used; {
		if e == nil {
			return errors.New("disk cache is busy")
		}
		item := e.Value.(*diskItem)
		e = e.Prev()
		if item.refs != 0 {
			continue
		}
		if err := d.remove(item); err != nil {
			return err
		}
	}
	d.used += n
	return nil
}

func (d *DiskCache) add(name string, size int64) {
	item := &diskItem{cache: d, name: name, size: size}
	item.element = d.lru.PushFront(item)
	d.items[name] = item
}

func (d *DiskCache) remove(item *diskItem) error {
	if d.items[item.name] != item {
		return nil
	}
	if err := d.root.Remove(item.name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	d.lru.Remove(item.element)
	delete(d.items, item.name)
	item.removed.Store(true)
	// Unlinking a damaged pack does not release its storage while
	// a search still holds its descriptor. Charge it until the last close.
	if item.refs == 0 {
		d.used -= item.size
	}
	return nil
}

// store publishes only a complete pack. Never hold the cache lock while
// hashing or writing repository data.
func (d *DiskCache) store(ctx context.Context, name string, t *tree) error {
	manifest, size, err := encodeManifest(ctx, name, t)
	if err != nil {
		return err
	}
	d.mu.Lock()
	if d.items[name] != nil {
		d.mu.Unlock()
		return nil
	}
	err = d.reserve(size)
	d.mu.Unlock()
	if err != nil {
		return err
	}
	tmp := ".fill-" + rand.Text()
	f, err := d.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err == nil {
		err = writePack(ctx, f, manifest)
		err = errors.Join(err, f.Close())
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err == nil {
		err = ctx.Err()
	}
	if err == nil && !d.closed && d.items[name] == nil {
		if err = d.root.Rename(tmp, name); err == nil {
			d.add(name, size)
			return nil
		}
	}
	if f != nil {
		if removeErr := d.root.Remove(tmp); removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) {
			// Charge abandoned bytes until the next open can clean them up.
			return errors.Join(err, removeErr)
		}
	}
	d.used -= size
	return err
}

func (item *diskItem) acquire() (func(), error) {
	d := item.cache
	d.mu.Lock()
	defer d.mu.Unlock()
	if item.removed.Load() || d.closed {
		return nil, fs.ErrNotExist
	}
	if item.refs == 0 {
		info, err := d.root.Lstat(item.name)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Size() != item.size {
			return nil, errCorrupt
		}
		f, err := d.root.Open(item.name)
		if err != nil {
			return nil, err
		}
		item.file = f
	}
	d.lru.MoveToFront(item.element)
	item.refs++
	return item.release, nil
}

func (item *diskItem) release() {
	d := item.cache
	d.mu.Lock()
	defer d.mu.Unlock()
	item.refs--
	if item.refs == 0 {
		item.file.Close()
		item.file = nil
		if item.removed.Load() && !d.closed {
			d.used -= item.size
		}
	}
}

func (item *diskItem) pin(ctx context.Context) error {
	_, err := searchscope.Pin(ctx, item, item.acquire)
	return err
}

func (item *diskItem) reader(ctx context.Context) (*os.File, func(), error) {
	pinned, err := searchscope.Pin(ctx, item, item.acquire)
	if err != nil {
		return nil, nil, err
	}
	if pinned {
		return item.file, func() {}, nil
	}
	release, err := item.acquire()
	if err != nil {
		return nil, nil, err
	}
	return item.file, release, nil
}

// restoreTree consults disk only after the caller has checked authorization.
// Each wrapper owns its metadata cache. No provider function or session
// object is stored in an on-disk snapshot.
func (p *provider) restoreTree(ctx context.Context, k key) *tree {
	scope := p.config.Disk
	if scope == nil || scope.cache == nil || ctx.Err() != nil {
		return nil
	}
	name := scope.name(k)
	d := scope.cache
	d.mu.Lock()
	item := d.items[name]
	d.mu.Unlock()
	if item == nil || item.removed.Load() {
		return nil
	}
	p.mu.Lock()
	skip := p.overLimit[item]
	p.mu.Unlock()
	if skip {
		return nil
	}
	t, err := item.load(ctx, k, p.config)
	if err != nil {
		p.diskFailure(ctx, item, err)
		return nil
	}
	p.put(t, 0)
	return t
}

func (p *provider) diskFailure(ctx context.Context, item *diskItem, err error) {
	if ctx.Err() != nil || item.removed.Load() {
		return
	}
	if errors.Is(err, errPackLimit) {
		// A fallback walk can perform thousands of lookups. Avoid parsing
		// the same manifest on each one. Key by the pack instance so that
		// a replacement is always checked, and bound stale references.
		p.mu.Lock()
		if p.overLimit[item] {
			p.mu.Unlock()
			return
		}
		if p.overLimit == nil || len(p.overLimit) >= maxRejections {
			p.overLimit = make(map[*diskItem]bool)
		}
		p.overLimit[item] = true
		p.mu.Unlock()
	} else {
		d := item.cache
		d.mu.Lock()
		err = errors.Join(err, d.remove(item))
		d.mu.Unlock()
	}
	if p.config.DiskError != nil {
		p.config.DiskError(err)
	}
}

func (p *provider) persist(ctx context.Context, t *tree) {
	scope := p.config.Disk
	if scope == nil || scope.cache == nil || len(t.absent) != 0 || ctx.Err() != nil {
		return
	}
	if err := scope.cache.store(ctx, scope.name(t.key), t); err != nil && ctx.Err() == nil && p.config.DiskError != nil {
		p.config.DiskError(err)
	}
}
