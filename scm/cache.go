package scm

import (
	"bytes"
	"container/list"
	"context"
	"slices"
	"strings"
	"sync"
)

type cacheKey struct {
	repo, commit, path string
	directory          bool
}

type cacheItem struct {
	key     cacheKey
	content []byte
	entries []TreeEntry
	byName  map[string]int
	size    int
}

type objectCache struct {
	Provider
	authorize func(context.Context, string) error
	budget    int

	mu    sync.Mutex
	used  int
	lru   list.List
	items map[cacheKey]*list.Element
}

// NewCache wraps immutable file and directory reads. Call Resolve first
// and pass the pinned commit ID to these methods. Create a separate wrapper
// for each provider and access scope. authorize must check that the caller
// can read the entire repository on each access, including cache hits.
// Other provider operations retain their original authorization behavior.
//
// maxBytes budgets content, names, object IDs, keys and estimated bookkeeping.
// The cache evicts least recently used entries and skips oversized objects.
// A nil authorize disables the wrapper. A nonpositive budget disables storage
// while still running the supplied check.
func NewCache(provider Provider, maxBytes int, authorize func(context.Context, string) error) Provider {
	if authorize == nil {
		return provider
	}
	return &objectCache{
		Provider: provider, authorize: authorize, budget: maxBytes,
		items: make(map[cacheKey]*list.Element),
	}
}

func (c *objectCache) check(ctx context.Context, repo string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := c.authorize(ctx, repo); err != nil {
		return err
	}
	return ctx.Err()
}

func (c *objectCache) PublishAuthor(repo string) (string, string, bool) {
	if authors, ok := c.Provider.(AuthorProvider); ok {
		return authors.PublishAuthor(repo)
	}
	return "", "", false
}

// Forge exposes the wrapped provider's optional Forge capability. Forge
// operations are not cached and keep the wrapped provider's authorization.
func (c *objectCache) Forge() (Forge, bool) { return AsForge(c.Provider) }

// Tags forwards to the wrapped provider, which applies its own access policy.
func (c *objectCache) Tags(ctx context.Context, repo string) ([]Tag, error) {
	return ListTags(ctx, c.Provider, repo)
}

func (c *objectCache) PrepareSearch(ctx context.Context, repo, commit string) error {
	preparer, ok := c.Provider.(SearchPreparer)
	if !ok {
		return nil
	}
	if err := c.check(ctx, repo); err != nil {
		return err
	}
	return preparer.PrepareSearch(ctx, repo, commit)
}

func (c *objectCache) ReadFile(ctx context.Context, repo, commit, name string) ([]byte, error) {
	if err := c.check(ctx, repo); err != nil {
		return nil, err
	}
	key := cacheKey{repo: repo, commit: commit, path: name}
	if item := c.get(key); item != nil {
		return bytes.Clone(item.content), nil
	}
	content, err := c.Provider.ReadFile(ctx, repo, commit, name)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.put(cacheItem{key: key, content: content})
	return content, nil
}

func (c *objectCache) ReadDir(ctx context.Context, repo, commit, name string) ([]Entry, error) {
	item, err := c.directory(ctx, repo, commit, name)
	if err != nil {
		return nil, err
	}
	return DirEntries(item.entries), nil
}

func (c *objectCache) ListTree(ctx context.Context, repo, commit, name string) ([]TreeEntry, error) {
	item, err := c.directory(ctx, repo, commit, name)
	if err != nil {
		return nil, err
	}
	return slices.Clone(item.entries), nil
}

func (c *objectCache) LookupEntry(ctx context.Context, repo, commit, dir, name string) (Entry, bool, error) {
	entry, found, err := c.LookupTreeEntry(ctx, repo, commit, dir, name)
	return entry.Entry(), found, err
}

func (c *objectCache) LookupTreeEntry(ctx context.Context, repo, commit, dir, name string) (TreeEntry, bool, error) {
	item, err := c.directory(ctx, repo, commit, dir)
	if err != nil {
		return TreeEntry{}, false, err
	}
	i, ok := item.byName[name]
	if item.byName == nil {
		// Listings too large to cache are used only once.
		i = slices.IndexFunc(item.entries, func(e TreeEntry) bool { return e.Name == name })
		ok = i >= 0
	}
	if !ok {
		return TreeEntry{}, false, nil
	}
	return item.entries[i], true, nil
}

// All directory operations share one immutable, validated listing.
func (c *objectCache) directory(ctx context.Context, repo, commit, name string) (*cacheItem, error) {
	if err := c.check(ctx, repo); err != nil {
		return nil, err
	}
	key := cacheKey{repo: repo, commit: commit, path: name, directory: true}
	if item := c.get(key); item != nil {
		return item, nil
	}
	entries, err := ListTree(ctx, c.Provider, repo, commit, name)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if err := ValidateEntryName(entry.Name); err != nil {
			return nil, err
		}
	}
	return c.put(cacheItem{key: key, entries: entries}), nil
}

func (c *objectCache) get(key cacheKey) *cacheItem {
	c.mu.Lock()
	defer c.mu.Unlock()
	elem := c.items[key]
	if elem == nil {
		return nil
	}
	c.lru.MoveToFront(elem)
	return elem.Value.(*cacheItem)
}

func (c *objectCache) put(item cacheItem) *cacheItem {
	item.size = 256 + len(item.key.repo) + len(item.key.commit) + len(item.key.path) + len(item.content)
	for _, entry := range item.entries {
		// TreeEntry plus an estimate for the name-to-offset map.
		item.size += 40 + 64 + len(entry.Name) + len(entry.OID)
	}
	if item.size > c.budget {
		return &item
	}
	item.content = bytes.Clone(item.content)
	item.entries = slices.Clone(item.entries)
	if len(item.entries) > 0 {
		item.byName = make(map[string]int, len(item.entries))
	}
	for i := range item.entries {
		e := &item.entries[i]
		e.Name = strings.Clone(e.Name)
		e.OID = strings.Clone(e.OID)
		if _, exists := item.byName[e.Name]; !exists {
			item.byName[e.Name] = i
		}
	}
	item.key.repo = strings.Clone(item.key.repo)
	item.key.commit = strings.Clone(item.key.commit)
	item.key.path = strings.Clone(item.key.path)

	c.mu.Lock()
	defer c.mu.Unlock()
	if elem := c.items[item.key]; elem != nil {
		c.lru.MoveToFront(elem)
		return elem.Value.(*cacheItem)
	}
	const maxEntries = 4096
	for item.size > c.budget-c.used || c.lru.Len() >= maxEntries {
		tail := c.lru.Back()
		old := c.lru.Remove(tail).(*cacheItem)
		delete(c.items, old.key)
		c.used -= old.size
	}
	c.items[item.key] = c.lru.PushFront(&item)
	c.used += item.size
	return &item
}
