package snapshot_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/snapshot"
)

// A commit's archive cannot change, so one that was rejected for what it
// holds is not fetched again, while a failed download or lookup is retried.
func TestRejectionsAreRemembered(t *testing.T) {
	committed, archived := manyDirs(40)
	t.Run("rejected", func(t *testing.T) {
		w := newWorld(t, committed, archived, worldOptions{adjust: onlyReadTree})
		for range 3 {
			w.prepare(t)
		}
		if len(w.rejections) != 3 || w.rejections[0] != w.rejections[2] || !strings.Contains(w.rejections[0].Error(), "more than 32 directories") {
			t.Fatalf("rejections = %v, want the same reason for each search", w.rejections)
		}
		if w.fetches.Load() != 1 || w.treeReads.Load() != 32 {
			t.Fatalf("%d fetches and %d tree reads for three searches, want those of one", w.fetches.Load(), w.treeReads.Load())
		}
		if got := w.readFile(t, "small/a.c"); got != "TODO\n" || w.base.reads != 1 {
			t.Fatalf("fallback = %q after %d provider reads", got, w.base.reads)
		}
	})
	t.Run("lookup failed", func(t *testing.T) {
		failed := errors.New("tree lookup failed")
		fail := true
		w := newWorld(t, committed, archived, worldOptions{adjust: func(archive *snapshot.Archive) {
			if fail {
				archive.ReadTree = func(context.Context, string) ([]snapshot.TreeEntry, error) { return nil, failed }
				archive.ReadTreeRecursive = archive.ReadTree
			}
		}})
		w.prepare(t)
		w.prepare(t)
		if len(w.rejections) != 2 || !errors.Is(w.rejections[1], failed) || w.fetches.Load() != 2 {
			t.Fatalf("rejections = %v after %d fetches, want a failed lookup retried", w.rejections, w.fetches.Load())
		}
		fail = false
		w.prepare(t)
		if len(w.accepted) != 1 || w.fetches.Load() != 3 {
			t.Fatalf("accepted = %v after %d fetches", w.accepted, w.fetches.Load())
		}
	})
	t.Run("listing failed", func(t *testing.T) {
		// Without the listing, the directories outnumber the tree reads.
		failed := errors.New("listing failed")
		w := newWorld(t, committed, archived, worldOptions{adjust: func(archive *snapshot.Archive) {
			archive.ReadTreeRecursive = func(context.Context, string) ([]snapshot.TreeEntry, error) { return nil, failed }
		}})
		w.prepare(t)
		w.prepare(t)
		if len(w.rejections) != 2 || !errors.Is(w.rejections[1], failed) || w.fetches.Load() != 2 {
			t.Fatalf("rejections = %v after %d fetches, want a failed listing retried", w.rejections, w.fetches.Load())
		}
	})
	t.Run("bounded", func(t *testing.T) {
		// The wrapper remembers 1024 commits, the latest ones.
		ctx := context.Background()
		fetched := make(map[string]int)
		body := archiveOf(t, archived)
		provider := snapshot.New(scm.NewMemory(), snapshot.Config{
			Authorize: func(context.Context, string) error { return nil },
			FetchArchive: func(_ context.Context, _, commit string) (snapshot.Archive, error) {
				fetched[commit]++
				return snapshot.Archive{Body: io.NopCloser(bytes.NewReader(body)), TreeID: strings.Repeat("1", 40), StripTopLevel: true}, nil
			},
		}).(scm.SearchPreparer)
		commit := func(i int) string { return fmt.Sprintf("%040d", i) }
		for i := range 1025 {
			if err := provider.PrepareSearch(ctx, "repo", commit(i)); err != nil {
				t.Fatal(err)
			}
		}
		for _, i := range []int{1024, 1, 0} {
			if err := provider.PrepareSearch(ctx, "repo", commit(i)); err != nil {
				t.Fatal(err)
			}
		}
		if fetched[commit(1024)] != 1 || fetched[commit(1)] != 1 || fetched[commit(0)] != 2 || len(fetched) != 1025 {
			t.Fatalf("fetches of the last, second and first commit = %d, %d, %d, want only the first forgotten",
				fetched[commit(1024)], fetched[commit(1)], fetched[commit(0)])
		}
	})
}

// repositories is a wrapper over the repositories slow, lack, junk and
// fast, whose names are as long as the "repo" that cacheBytes assumes. The
// archives of slow and lack leave a file out, and the archive of junk adds
// one, for which it is rejected. The verification of slow and of junk waits
// in the tree listing until release is closed. The archive of fast matches
// its commit.
type repositories struct {
	provider   scm.Provider
	base       *countedProvider
	pin        string
	entered    chan struct{}
	release    chan struct{}
	fetches    map[string]*atomic.Int64
	rejections chan error
}

func newRepositories(t *testing.T, config snapshot.Config) *repositories {
	t.Helper()
	committed := map[string]gitFile{"only": {data: "base\n"}, "gone": {data: "x\n"}}
	objects := gitTree(committed)
	objects.flat = objects.list("", objects.root)
	partial := archiveOf(t, map[string]gitFile{"only": committed["only"]})
	junk := archiveOf(t, map[string]gitFile{"only": committed["only"], "added": {data: "x\n"}})
	bodies := map[string][]byte{"fast": archiveOf(t, committed), "slow": partial, "lack": partial, "junk": junk}
	memory := scm.NewMemory()
	r := &repositories{
		base: &countedProvider{Provider: memory}, entered: make(chan struct{}, 8), release: make(chan struct{}),
		fetches: map[string]*atomic.Int64{"fast": {}, "slow": {}, "lack": {}, "junk": {}}, rejections: make(chan error, 8),
	}
	for repo := range bodies {
		pin, err := memory.Seed(repo, "main", map[string][]byte{"only": []byte("base\n"), "gone": []byte("x\n")})
		if err != nil {
			t.Fatal(err)
		}
		r.pin = pin
	}
	config.Authorize = func(context.Context, string) error { return nil }
	config.Rejected = func(_, _ string, err error) { r.rejections <- err }
	config.FetchArchive = func(_ context.Context, repo, _ string) (snapshot.Archive, error) {
		r.fetches[repo].Add(1)
		return snapshot.Archive{
			Body: io.NopCloser(bytes.NewReader(bodies[repo])), TreeID: objects.root, StripTopLevel: true,
			ReadTreeRecursive: func(ctx context.Context, _ string) ([]snapshot.TreeEntry, error) {
				if repo != "slow" && repo != "junk" {
					return slices.Clone(objects.flat), nil
				}
				r.entered <- struct{}{}
				select {
				case <-r.release:
					return slices.Clone(objects.flat), nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			},
		}, nil
	}
	r.provider = snapshot.New(r.base, config)
	return r
}

func (r *repositories) prepare(ctx context.Context, repo string) error {
	return r.provider.(scm.SearchPreparer).PrepareSearch(ctx, repo, r.pin)
}

// accepted requires that no archive was rejected.
func (r *repositories) accepted(t *testing.T) {
	t.Helper()
	select {
	case err := <-r.rejections:
		t.Fatalf("archive rejected: %v", err)
	default:
	}
}

// One repository's archive is verified against tree objects from the
// network while searches of other repositories go on, and other searches of
// the same commit wait for it instead of fetching the archive again.
func TestVerificationDoesNotBlockOtherRepositories(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r := newRepositories(t, snapshot.Config{})
	slow := make(chan error, 3)
	go func() { slow <- r.prepare(ctx, "slow") }()
	<-r.entered
	go func() { slow <- r.prepare(ctx, "slow") }()
	// A search that gives up does not take the load with it.
	gone, giveUp := context.WithCancel(ctx)
	go func() { slow <- r.prepare(gone, "slow") }()
	if err := r.prepare(ctx, "fast"); err != nil {
		t.Fatalf("a search of another repository waited for the verification: %v", err)
	}
	if data, err := r.provider.ReadFile(ctx, "fast", r.pin, "gone"); err != nil || string(data) != "x\n" || r.base.reads != 0 {
		t.Fatalf("ReadFile = %q, %v after %d provider reads", data, err, r.base.reads)
	}
	giveUp()
	close(r.release)
	var cancelled int
	for range 3 {
		if err := <-slow; errors.Is(err, context.Canceled) {
			cancelled++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if cancelled > 1 || r.fetches["slow"].Load() != 1 || r.fetches["fast"].Load() != 1 {
		t.Fatalf("%d searches cancelled, %d and %d fetches", cancelled, r.fetches["slow"].Load(), r.fetches["fast"].Load())
	}
	if data, err := r.provider.ReadFile(ctx, "slow", r.pin, "only"); err != nil || string(data) != "base\n" || r.base.reads != 0 {
		t.Fatalf("ReadFile = %q, %v after %d provider reads", data, err, r.base.reads)
	}
	r.accepted(t)
}

// oneArchive fits one archive, even while reconciling the extra "added"
// entry in junk, but cannot hold a second beside one being verified.
var oneArchive = snapshot.Config{MaxCacheBytes: cacheBytes(len("base\n")+len("x\n"), "only", "gone", "added")}

// A search that is cancelled while its archive is verified gives the
// archive's room back and leaves a search that waited for it to load the
// archive itself.
func TestCancelledVerificationIsRetried(t *testing.T) {
	r := newRepositories(t, oneArchive)
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() { first <- r.prepare(ctx, "slow") }()
	<-r.entered
	patient, giveUp := context.WithTimeout(context.Background(), 30*time.Second)
	defer giveUp()
	waiter := make(chan error, 1)
	go func() { waiter <- r.prepare(patient, "slow") }()
	// Let the second search find the first one's load and wait for it.
	time.Sleep(100 * time.Millisecond)
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled search = %v", err)
	}
	select {
	case <-r.entered:
	case err := <-waiter:
		t.Fatalf("the waiting search returned %v without loading the archive", err)
	}
	close(r.release)
	if err := <-waiter; err != nil {
		t.Fatal(err)
	}
	if data, err := r.provider.ReadFile(context.Background(), "slow", r.pin, "only"); err != nil || string(data) != "base\n" || r.base.reads != 0 || r.fetches["slow"].Load() != 2 {
		t.Fatalf("ReadFile = %q, %v after %d provider reads and %d fetches", data, err, r.base.reads, r.fetches["slow"].Load())
	}
	r.accepted(t)
}

// Searches that wait for a load learn why its archive was rejected. The
// rejected archive gives its room in the cache back, to a load that waits
// for it.
func TestRejectedVerificationIsSharedAndReleased(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r := newRepositories(t, oneArchive)
	searches := make(chan error, 2)
	go func() { searches <- r.prepare(ctx, "junk") }()
	<-r.entered
	go func() { searches <- r.prepare(ctx, "junk") }()
	// A search of another repository waits for room in the cache.
	fast := make(chan error, 1)
	go func() { fast <- r.prepare(ctx, "fast") }()
	// Let the second search find the first one's load and wait for it.
	time.Sleep(100 * time.Millisecond)
	close(r.release)
	for range 2 {
		if err := <-searches; err != nil {
			t.Fatal(err)
		}
		select {
		case reason := <-r.rejections:
			if !strings.Contains(reason.Error(), `the archive has "added", which the commit's tree does not`) {
				t.Fatalf("rejection = %v", reason)
			}
		case <-ctx.Done():
			t.Fatal("a search of the rejected archive did not report the rejection")
		}
	}
	if r.fetches["junk"].Load() != 1 {
		t.Fatalf("%d fetches for two searches", r.fetches["junk"].Load())
	}
	if err := <-fast; err != nil {
		t.Fatalf("a search that waited for the rejected archive's room: %v", err)
	}
	if data, err := r.provider.ReadFile(ctx, "fast", r.pin, "only"); err != nil || string(data) != "base\n" || r.base.reads != 0 {
		t.Fatalf("ReadFile = %q, %v after %d provider reads", data, err, r.base.reads)
	}
	r.accepted(t)
}

// An archive that is being verified outside the loading lock still counts
// against the cache, so the wrapper never holds more than the cache and one
// archive that is being parsed.
func TestArchivesBeingVerifiedCountAgainstTheCache(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r := newRepositories(t, oneArchive)
	slow, fast := make(chan error, 1), make(chan error, 1)
	go func() { slow <- r.prepare(ctx, "slow") }()
	<-r.entered
	go func() { fast <- r.prepare(ctx, "fast") }()
	select {
	case err := <-fast:
		t.Fatalf("a second archive was cached beside the one being verified: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(r.release)
	if err := <-slow; err != nil {
		t.Fatal(err)
	}
	if err := <-fast; err != nil {
		t.Fatal(err)
	}
	// The second archive took the place of the first.
	if data, err := r.provider.ReadFile(ctx, "fast", r.pin, "only"); err != nil || string(data) != "base\n" || r.base.reads != 0 {
		t.Fatalf("ReadFile = %q, %v after %d provider reads", data, err, r.base.reads)
	}
	if data, err := r.provider.ReadFile(ctx, "slow", r.pin, "only"); err != nil || string(data) != "base\n" || r.base.reads != 1 {
		t.Fatalf("ReadFile = %q, %v after %d provider reads, want the first archive evicted", data, err, r.base.reads)
	}
	r.accepted(t)
}

// Verification adds the paths that the archive left out, so an archive can
// outgrow the room that was reserved for it. If other archives that are
// being verified hold the rest of the cache, it is not cached, and the next
// search loads it again.
func TestArchiveThatOutgrowsItsReservationIsNotCached(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// Room for two archives as they are parsed, and not for the entry
	// that verification adds to each.
	parsed := cacheBytes(len("base\n"), "only")
	r := newRepositories(t, snapshot.Config{MaxCacheBytes: 2*parsed + 100})
	slow := make(chan error, 1)
	go func() { slow <- r.prepare(ctx, "slow") }()
	<-r.entered
	if err := r.prepare(ctx, "lack"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-r.rejections:
		if !strings.Contains(err.Error(), "cache is full of archives that are being verified") {
			t.Fatalf("rejection = %v", err)
		}
	default:
		t.Fatal("an archive was cached beyond the cache's size")
	}
	if data, err := r.provider.ReadFile(ctx, "lack", r.pin, "gone"); err != nil || string(data) != "x\n" || r.base.reads != 1 {
		t.Fatalf("ReadFile = %q, %v after %d provider reads, want the wrapped provider's", data, err, r.base.reads)
	}
	close(r.release)
	if err := <-slow; err != nil {
		t.Fatal(err)
	}
	// The rejection was for the moment, not for the commit.
	if err := r.prepare(ctx, "lack"); err != nil || r.fetches["lack"].Load() != 2 {
		t.Fatalf("PrepareSearch = %v after %d fetches", err, r.fetches["lack"].Load())
	}
	r.accepted(t)
	if data, err := r.provider.ReadFile(ctx, "lack", r.pin, "only"); err != nil || string(data) != "base\n" || r.base.reads != 1 {
		t.Fatalf("ReadFile = %q, %v after %d provider reads", data, err, r.base.reads)
	}
}
