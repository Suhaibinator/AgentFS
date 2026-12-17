// Package searchscope ties immutable provider resources to a single search.
// Contexts reach providers through ordinary SCM wrappers and VFS calls.
package searchscope

import (
	"context"
	"sync"
)

type contextKey struct{}

type scope struct {
	mu   sync.Mutex
	pins map[any]func()
}

// Begin returns a context and a function to release its pins after traversal.
func Begin(ctx context.Context) (context.Context, func()) {
	s := &scope{pins: make(map[any]func())}
	return context.WithValue(ctx, contextKey{}, s), func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, release := range s.pins {
			release()
		}
		s.pins = nil
	}
}

// Pin acquires a resource once per search. Without a search scope the caller
// must use an ordinary short-lived read. key must be comparable.
func Pin(ctx context.Context, key any, acquire func() (release func(), err error)) (bool, error) {
	s, _ := ctx.Value(contextKey{}).(*scope)
	if s == nil {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pins == nil {
		return false, nil
	}
	if s.pins[key] == nil {
		release, err := acquire()
		if err != nil {
			return false, err
		}
		s.pins[key] = release
	}
	return true, nil
}
