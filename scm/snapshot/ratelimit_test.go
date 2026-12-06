package snapshot_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/snapshot"
)

// A rate limit on the archive, the tree listing, a tree read or a blob read
// fails the search with the rate-limit error. The wrapper neither reads
// file by file, which would send many more requests to a host that asked
// for fewer, nor remembers the limit as a rejection, since it is transient:
// the next search fetches the archive again.
func TestRateLimitsFailTheSearchWithoutBeingRemembered(t *testing.T) {
	limited := &scm.RateLimitError{Provider: "GitHub", Host: "api.github.test", Resource: "core", Status: 403, RetryAt: time.Now().Add(time.Hour)}
	committed, archived := manyDirs(40)
	for _, test := range []struct {
		name  string
		limit func(*snapshot.Archive)
	}{
		{"listing", func(archive *snapshot.Archive) {
			archive.ReadTreeRecursive = func(context.Context, string) ([]snapshot.TreeEntry, error) { return nil, limited }
		}},
		{"tree read", func(archive *snapshot.Archive) {
			onlyReadTree(archive)
			archive.ReadTree = func(context.Context, string) ([]snapshot.TreeEntry, error) { return nil, limited }
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			limit := true
			w := newWorld(t, committed, archived, worldOptions{adjust: func(archive *snapshot.Archive) {
				if limit {
					test.limit(archive)
				}
			}})
			err := w.provider.(scm.SearchPreparer).PrepareSearch(context.Background(), "repo", w.pin)
			if !errors.Is(err, scm.ErrRateLimited) || !errors.As(err, new(*scm.RateLimitError)) {
				t.Fatalf("PrepareSearch = %v, want the rate limit", err)
			}
			if len(w.rejections) != 0 || w.base.reads != 0 || w.treeReads.Load() != 0 {
				t.Fatalf("rejections %v, %d provider reads, %d tree reads after a rate limit", w.rejections, w.base.reads, w.treeReads.Load())
			}
			// After the limit resets, the archive is fetched again and used.
			limit = false
			w.prepare(t)
			if w.fetches.Load() != 2 || len(w.accepted) != 1 || len(w.rejections) != 0 {
				t.Fatalf("%d fetches, accepted %v, rejections %v", w.fetches.Load(), w.accepted, w.rejections)
			}
		})
	}

	t.Run("download", func(t *testing.T) {
		base := &countedProvider{Provider: scm.NewMemory()}
		var rejected []error
		fetches := 0
		wrapped := snapshot.New(base, snapshot.Config{
			Authorize: func(context.Context, string) error { return nil },
			Rejected:  func(_, _ string, err error) { rejected = append(rejected, err) },
			FetchArchive: func(context.Context, string, string) (snapshot.Archive, error) {
				fetches++
				return snapshot.Archive{}, limited
			},
		})
		for range 2 {
			if err := wrapped.(scm.SearchPreparer).PrepareSearch(context.Background(), "repo", "c0ffee"); !errors.Is(err, scm.ErrRateLimited) {
				t.Fatalf("PrepareSearch = %v", err)
			}
		}
		if fetches != 2 || len(rejected) != 0 || base.reads != 0 {
			t.Fatalf("%d fetches, rejections %v, %d provider reads", fetches, rejected, base.reads)
		}
	})

	t.Run("blob read", func(t *testing.T) {
		committed := map[string]gitFile{".gitignore": {data: "*.o\n"}, "main.c": {data: "int main;\n"}}
		w := newWorld(t, committed, map[string]gitFile{"main.c": committed["main.c"]}, worldOptions{adjust: func(archive *snapshot.Archive) {
			archive.ReadBlob = func(context.Context, string) ([]byte, error) { return nil, limited }
		}})
		w.requireAccepted(t)
		if _, err := w.provider.ReadFile(context.Background(), "repo", w.pin, ".gitignore"); !errors.Is(err, scm.ErrRateLimited) || w.base.reads != 0 {
			t.Fatalf("ReadFile = %v after %d provider reads", err, w.base.reads)
		}
	})
}
