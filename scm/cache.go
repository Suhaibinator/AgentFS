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
	entries []Entry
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

// NewCache wraps immutable ReadFile and ReadDir operations. Call Resolve first
// and pass the pinned commit ID to these methods. Create a separate wrapper
// for each provider and access scope. authorize must check that the caller
// can read the entire repository on each access, including cache hits.
// Other provider operations retain their original authorization behavior.
//
// maxBytes budgets content, names, keys and estimated bookkeeping. The cache
// evicts least recently used entries and skips objects larger than its budget.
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
	if err := c.check(ctx, repo); err != nil {
		return nil, err
	}
	key := cacheKey{repo: repo, commit: commit, path: name, directory: true}
	if item := c.get(key); item != nil {
		return slices.Clone(item.entries), nil
	}
	entries, err := c.Provider.ReadDir(ctx, repo, commit, name)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.put(cacheItem{key: key, entries: entries})
	return entries, nil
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

func (c *objectCache) put(item cacheItem) {
	item.size = 256 + len(item.key.repo) + len(item.key.commit) + len(item.key.path) + len(item.content)
	for _, entry := range item.entries {
		item.size += 24 + len(entry.Name)
	}
	if item.size > c.budget {
		return
	}
	item.content = bytes.Clone(item.content)
	item.entries = slices.Clone(item.entries)
	for i := range item.entries {
		item.entries[i].Name = strings.Clone(item.entries[i].Name)
	}
	item.key.repo = strings.Clone(item.key.repo)
	item.key.commit = strings.Clone(item.key.commit)
	item.key.path = strings.Clone(item.key.path)

	c.mu.Lock()
	defer c.mu.Unlock()
	if elem := c.items[item.key]; elem != nil {
		c.lru.MoveToFront(elem)
		return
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
}
