package session

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

func TestMemoryConcurrentApplyCommitsOneReceipt(t *testing.T) {
	store := NewMemory()
	ctx := context.Background()
	scope := Scope{SessionID: 1, OwnerID: 2}
	var calls atomic.Int32
	update := func(head uint64) (uint64, []byte, error) {
		calls.Add(1)
		if head != 0 {
			t.Errorf("initial head = %d, want 0", head)
		}
		id, err := store.Put(ctx, scope, StateKind, []byte("state"))
		return id, []byte("receipt"), err
	}

	start := make(chan struct{})
	var workers sync.WaitGroup
	for range 16 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			result, err := store.Apply(ctx, scope, "key", "digest", update)
			if string(result) != "receipt" || err != nil {
				t.Errorf("Apply = %q, %v", result, err)
			}
			if len(result) > 0 {
				result[0] = 'X'
			}
		}()
	}
	close(start)
	workers.Wait()
	if calls.Load() != 1 {
		t.Fatalf("callback ran %d times, want 1", calls.Load())
	}
	if _, err := store.Apply(ctx, scope, "key", "different", update); !errors.Is(err, ErrKeyReuse) {
		t.Errorf("key reuse error = %v", err)
	}
	if _, err := store.Apply(ctx, Scope{SessionID: scope.SessionID, OwnerID: 3}, "key", "digest", update); !errors.Is(err, ErrOwnerMismatch) {
		t.Errorf("owner mismatch error = %v", err)
	}

	fail := errors.New("update failed")
	if _, err := store.Apply(ctx, scope, "retry", "failed", func(uint64) (uint64, []byte, error) {
		return 999, []byte("failed receipt"), fail
	}); !errors.Is(err, fail) {
		t.Errorf("failed callback error = %v", err)
	}
	if _, err := store.Apply(ctx, scope, "retry", "success", func(head uint64) (uint64, []byte, error) {
		data, err := store.Get(ctx, scope, StateKind, head, 5)
		if string(data) != "state" || err != nil {
			t.Errorf("head state = %q, %v", data, err)
		}
		return head, nil, nil
	}); err != nil {
		t.Fatal(err)
	}
}
