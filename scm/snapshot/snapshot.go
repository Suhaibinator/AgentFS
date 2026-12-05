// Package snapshot optionally accelerates immutable Git reads with verified
// repository archives. Archives are parsed in memory and never written to disk.
package snapshot

import (
	"bytes"
	"container/list"
	"context"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/Suhaibinator/AgentFS/scm"
)

// Archive identifies a tar.gz stream and the trusted root tree object ID of
// the requested commit. Acquire TreeID from pinned Git metadata independently
// of the archive contents. Prefix is the archive's enclosing directory, or
// empty for a rootless archive. StripTopLevel infers a single enclosing
// directory and requires an empty Prefix. The wrapper closes Body.
type Archive struct {
	Body          io.ReadCloser
	TreeID        string
	Prefix        string
	StripTopLevel bool
}

// Config controls archive loading. FetchArchive must access only the configured
// provider's repository and the supplied immutable commit, using authorized
// host credentials. Authorize must enforce the caller's current repository-wide
// read grant and is called before each lookup, including cache hits. Use one
// wrapper per provider and authorization scope.
//
// Nonpositive limits use defaults of 64 MiB cache, 32 MiB compressed and 64 MiB
// decompressed per archive, 32,768 entries, and 16 MiB per regular file.
type Config struct {
	FetchArchive         func(ctx context.Context, repo, commit string) (Archive, error)
	Authorize            func(ctx context.Context, repo string) error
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
	dirs  map[string][]scm.Entry
	files map[string][]byte
}

type provider struct {
	scm.Provider
	config Config
	load   chan struct{}

	mu    sync.Mutex
	used  int64
	lru   list.List
	items map[key]*list.Element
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
		items:    make(map[key]*list.Element),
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
// leave the underlying pinned reads available.
func (p *provider) PrepareSearch(ctx context.Context, repo, commit string) error {
	if err := p.check(ctx, repo); err != nil {
		return err
	}
	k := key{repo: repo, commit: commit}
	if p.get(k) != nil {
		return nil
	}
	// Bound concurrent parsing and share a successful fetch among waiters.
	select {
	case p.load <- struct{}{}:
		defer func() { <-p.load }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := p.check(ctx, repo); err != nil {
		return err
	}
	if p.get(k) != nil {
		return nil
	}
	archive, err := p.config.FetchArchive(ctx, repo, commit)
	if archive.Body != nil {
		defer archive.Body.Close()
	}
	if err == nil && archive.Body != nil {
		if verified, err := parse(ctx, k, archive, p.config); err == nil && ctx.Err() == nil {
			p.put(verified)
		}
	}
	return ctx.Err()
}

func (p *provider) ReadDir(ctx context.Context, repo, commit, name string) ([]scm.Entry, error) {
	if err := p.check(ctx, repo); err != nil {
		return nil, err
	}
	if archived := p.get(key{repo: repo, commit: commit}); archived != nil {
		if name != "" && !validPath(name) {
			return nil, fs.ErrInvalid
		}
		entries, ok := archived.dirs[name]
		if !ok {
			return nil, fs.ErrNotExist
		}
		return slices.Clone(entries), nil
	}
	return p.Provider.ReadDir(ctx, repo, commit, name)
}

func (p *provider) ReadFile(ctx context.Context, repo, commit, name string) ([]byte, error) {
	if err := p.check(ctx, repo); err != nil {
		return nil, err
	}
	if archived := p.get(key{repo: repo, commit: commit}); archived != nil {
		if name == "" || !validPath(name) {
			return nil, fs.ErrInvalid
		}
		data, ok := archived.files[name]
		if !ok {
			return nil, fs.ErrNotExist
		}
		return bytes.Clone(data), nil
	}
	return p.Provider.ReadFile(ctx, repo, commit, name)
}

func (p *provider) get(k key) *tree {
	p.mu.Lock()
	defer p.mu.Unlock()
	elem := p.items[k]
	if elem == nil {
		return nil
	}
	p.lru.MoveToFront(elem)
	return elem.Value.(*tree)
}

func (p *provider) put(t *tree) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for t.size > p.config.MaxCacheBytes-p.used {
		old := p.lru.Remove(p.lru.Back()).(*tree)
		delete(p.items, old.key)
		p.used -= old.size
	}
	p.items[t.key] = p.lru.PushFront(t)
	p.used += t.size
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
