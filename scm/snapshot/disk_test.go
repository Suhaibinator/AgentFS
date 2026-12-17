package snapshot_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/snapshot"
	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/vfs"
)

func openDisk(t *testing.T, dir string, maxBytes int64) *snapshot.DiskCache {
	t.Helper()
	cache, err := snapshot.NewDiskCache(dir, maxBytes)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cache.Close(); err != nil {
			t.Error(err)
		}
	})
	return cache
}

func diskConfig(t *testing.T, cache *snapshot.DiskCache, domain, provider string) snapshot.Config {
	t.Helper()
	scope, err := cache.Scope(domain, provider)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot.Config{Disk: scope, DiskError: func(err error) { t.Errorf("unexpected disk error: %v", err) }}
}

func diskPacks(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "agentfs-snapshots-v1", "*.pack"))
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestDiskVerifiedRoundTrip(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	cache := openDisk(t, dir, 1<<20)
	files := map[string]gitFile{
		"empty": {}, "legacy": {mode: "100664"}, "dir/cmd": {data: "hello", mode: "100755"},
		"dir/link":           {data: "../../outside", mode: "120000"},
		"mod":                {data: strings.Repeat("1", 40), mode: "160000"},
		"dir/nested/missing": {data: "missing"}, "rewritten": {data: "original"},
	}
	archived := without(files, func(s string) bool { return strings.HasSuffix(s, "missing") })
	archived["rewritten"] = gitFile{data: "changed"}
	w := newWorld(t, files, archived, worldOptions{limits: diskConfig(t, cache, "team", "github")})
	w.requireAccepted(t)
	if len(diskPacks(t, dir)) != 0 {
		t.Fatal("incomplete pack published")
	}
	for _, name := range []string{"dir/nested/missing", "rewritten"} {
		if got := w.readFile(t, name); got != files[name].data {
			t.Fatalf("%q = %q", name, got)
		}
	}
	if err := cache.Close(); err != nil {
		t.Fatal(err)
	}
	cache = openDisk(t, dir, 1<<20)
	saved := newWorld(t, files, archived, worldOptions{limits: diskConfig(t, cache, "team", "github")})
	// Direct metadata reads before PrepareSearch must not go to GitHub.
	for _, dir := range []string{"", "dir", "dir/nested"} {
		list, err := scm.ListTree(ctx, saved.provider, "repo", saved.pin, dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range list {
			name := filepath.ToSlash(filepath.Join(dir, e.Name))
			if e.OID != w.objects.ids[name] {
				t.Errorf("%q has OID %q", name, e.OID)
			}
			if name == "mod" && e.Mode != fs.ModeIrregular {
				t.Errorf("gitlink mode %v", e.Mode)
			}
			if name == "dir/link" && e.Mode.Type() != fs.ModeSymlink {
				t.Errorf("link mode %v", e.Mode)
			}
			if name == "dir/cmd" && e.Mode != 0755 {
				t.Errorf("executable mode %v", e.Mode)
			}
		}
	}
	saved.prepare(t)
	if _, err := saved.provider.ReadFile(ctx, "repo", saved.pin, "mod"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("gitlink returned a blob: %v", err)
	}
	for name, expected := range files {
		if name != "mod" && saved.readFile(t, name) != expected.data {
			t.Errorf("wrong body for %q", name)
		}
	}
	if saved.fetches.Load() != 0 || saved.blobReads.Load() != 0 || saved.base.reads != 0 {
		t.Fatal("warm pack used upstream")
	}
	for _, name := range []string{"../outside", "/etc/passwd", "dir/link/child", "dir/../empty"} {
		if _, err := saved.provider.ReadFile(ctx, "repo", saved.pin, name); err == nil {
			t.Errorf("read %q", name)
		}
	}
}

func TestDiskConcurrentWrappersAndGrants(t *testing.T) {
	dir := t.TempDir()
	d := openDisk(t, dir, 1<<20)
	ctx := t.Context()
	files := map[string]gitFile{"a": {data: "match\n"}}
	body, id := archiveOf(t, files), gitTree(files).root
	var downloads, grants atomic.Int32
	var denied atomic.Bool
	c := diskConfig(t, d, "org", "github")
	c.Authorize = func(_ context.Context, repo string) error {
		grants.Add(1)
		if denied.Load() || repo == "private" {
			return fs.ErrPermission
		}
		return nil
	}
	c.FetchArchive = func(context.Context, string, string) (snapshot.Archive, error) {
		downloads.Add(1)
		return snapshot.Archive{TreeID: id, StripTopLevel: true, Body: io.NopCloser(bytes.NewReader(body))}, nil
	}
	c.Rejected = func(_, _ string, err error) { t.Error(err) }
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			p := snapshot.New(scm.NewMemory(), c)
			if err := p.(scm.SearchPreparer).PrepareSearch(ctx, "owner/repo", "pin"); err != nil {
				t.Error(err)
				return
			}
			data, err := p.ReadFile(ctx, "owner/repo", "pin", "a")
			if err != nil || string(data) != "match\n" {
				t.Errorf("read %q, %v", data, err)
				return
			}
			data[0] = 'X'
		})
	}
	wg.Wait()
	if downloads.Load() != 1 {
		t.Fatalf("concurrent downloads = %d", downloads.Load())
	}
	for _, scope := range [][4]string{
		{"org", "other", "owner/repo", "pin"},
		{"other", "github", "owner/repo", "pin"},
		{"org", "github", "owner/other", "pin"},
		{"org", "github", "owner/repo", "newpin"},
	} {
		other := c
		other.Disk = diskConfig(t, d, scope[0], scope[1]).Disk
		p := snapshot.New(scm.NewMemory(), other)
		if err := p.(scm.SearchPreparer).PrepareSearch(ctx, scope[2], scope[3]); err != nil {
			t.Fatal(err)
		}
	}
	if downloads.Load() != 5 || len(diskPacks(t, dir)) != 5 {
		t.Fatal("cache crossed a scope, repository or revision boundary")
	}
	p := snapshot.New(scm.NewMemory(), c)
	if data, err := p.ReadFile(ctx, "owner/repo", "pin", "a"); err != nil || string(data) != "match\n" {
		t.Fatalf("warm read: %q %v", data, err)
	}
	before := grants.Load()
	for _, repo := range []string{"private", "owner/repo"} {
		denied.Store(repo == "owner/repo")
		_, read := p.ReadFile(ctx, repo, "pin", "a")
		_, list := p.ReadDir(ctx, repo, "pin", "")
		_, tree := scm.ListTree(ctx, p, repo, "pin", "")
		_, _, entry := scm.LookupEntry(ctx, p, repo, "pin", "", "a")
		for _, err := range []error{read, list, tree, entry, p.(scm.SearchPreparer).PrepareSearch(ctx, repo, "pin")} {
			if !errors.Is(err, fs.ErrPermission) {
				t.Errorf("%s: got %v", repo, err)
			}
		}
	}
	if grants.Load() != before+10 || downloads.Load() != 5 {
		t.Fatal("authorization bypass")
	}
}

func TestDiskDamageAndLoss(t *testing.T) {
	for _, damage := range []string{"disappeared", "truncated", "manifest", "body"} {
		t.Run(damage, func(t *testing.T) {
			dir := t.TempDir()
			d := openDisk(t, dir, 1<<20)
			cfg := diskConfig(t, d, "org", "remote")
			var reports int
			cfg.DiskError = func(error) { reports++ }
			files := map[string]gitFile{"file": {data: "match"}}
			newWrapper := func() *world { return newWorld(t, files, files, worldOptions{limits: cfg}) }
			newWrapper().prepare(t)
			name := diskPacks(t, dir)[0]
			b, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			switch damage {
			case "disappeared":
				err = os.Remove(name)
			case "truncated":
				err = os.Truncate(name, 1)
			case "manifest":
				b[0] ^= 1
				err = os.WriteFile(name, b, 0600)
			case "body":
				b[len(b)-1] ^= 1
				err = os.WriteFile(name, b, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			recovered := newWrapper()
			recovered.prepare(t)
			if recovered.readFile(t, "file") != "match" || reports == 0 {
				t.Fatal("corruption was not reported and recovered")
			}
			recovered.prepare(t)
			warm := newWrapper()
			if warm.readFile(t, "file") != "match" || warm.base.reads != 0 {
				t.Fatal("recovery did not repopulate disk")
			}
		})
	}
}

func TestDiskLimitsAndRejections(t *testing.T) {
	dir := t.TempDir()
	files := map[string]gitFile{"file": {data: "match"}}
	if _, err := snapshot.NewDiskCache(dir, 0); err == nil {
		t.Fatal("accepted unbounded disk cache")
	}
	d := openDisk(t, dir, 1)
	if _, err := d.Scope("", "github"); err == nil {
		t.Fatal("empty security domain")
	}
	if _, err := d.Scope("team", ""); err == nil {
		t.Fatal("empty provider")
	}
	cfg := diskConfig(t, d, "team", "github")
	var reports int
	cfg.DiskError = func(error) { reports++ }
	w := newWorld(t, files, files, worldOptions{limits: cfg})
	w.prepare(t)
	if w.readFile(t, "file") != "match" || w.base.reads != 0 || reports != 1 || len(diskPacks(t, dir)) != 0 {
		t.Fatal("oversize pack disrupted verified memory reads")
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(dir, "agentfs-snapshots-v1", ".fill-abandoned")
	if err := os.WriteFile(tmp, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	d = openDisk(t, dir, 1<<20)
	if _, err := os.Stat(tmp); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("staging file survived reopen: %v", err)
	}
	bad := newWorld(t, files, map[string]gitFile{"alien": {data: "unverified"}}, worldOptions{limits: diskConfig(t, d, "team", "github")})
	bad.prepare(t)
	if len(bad.rejections) == 0 || len(diskPacks(t, dir)) != 0 {
		t.Fatal("published unverified bytes")
	}
}

// Hold the walk between the first and second results. The other search
// must be able to complete without evicting a snapshot in use.
type onFirstWrite struct {
	once sync.Once
	run  func()
	buf  bytes.Buffer
}

func (o *onFirstWrite) Write(b []byte) (int, error) {
	o.once.Do(o.run)
	return o.buf.Write(b)
}

func TestDiskEvictionDuringWalk(t *testing.T) {
	dir := t.TempDir()
	d := openDisk(t, dir, 260)
	files := map[string]gitFile{"a": {data: "match\n"}, "b": {data: "match\n"}}
	other := map[string]gitFile{"c": {data: "match\n"}, "d": {data: "match\n"}}
	cfg := diskConfig(t, d, "org", "remote")
	var busy int
	cfg.DiskError = func(error) { busy++ }
	worldFor := func(f map[string]gitFile) *world { return newWorld(t, f, f, worldOptions{limits: cfg}) }
	worldFor(files).prepare(t)
	w := worldFor(files)
	state := vfs.NewState()
	state.Mounts["/repo"] = vfs.Mount{Provider: "test", Repository: "repo", Commit: w.pin}
	ws, err := vfs.Open(state, map[string]scm.Provider{"test": w.provider})
	if err != nil {
		t.Fatal(err)
	}
	out := &onFirstWrite{run: func() {
		otherWorld := worldFor(other)
		otherWorld.prepare(t)
		if otherWorld.readFile(t, "d") != "match\n" {
			t.Error("concurrent search failed")
		}
	}}
	var diag bytes.Buffer
	status, err := shell.New().Run(t.Context(), ws, "rg match /repo", out, &diag)
	if err != nil || status != 0 || diag.Len() != 0 || out.buf.String() != "/repo/a:match\n/repo/b:match\n" || w.base.reads != 0 || busy != 1 {
		t.Fatalf("walk = %d, %v, %q, %q, %d fallbacks, %d busy", status, err, out.buf.String(), diag.String(), w.base.reads, busy)
	}
	worldFor(other).prepare(t)
	if busy != 1 || len(diskPacks(t, dir)) != 1 {
		t.Fatal("search did not release pack after completion")
	}
	if warm := worldFor(other); warm.readFile(t, "d") != "match\n" || warm.base.reads != 0 {
		t.Fatal("wrong surviving entry")
	}
	w.prepare(t)
	if w.fetches.Load() != 1 {
		t.Fatalf("stale pack used after eviction: %d fetches", w.fetches.Load())
	}
}

func TestDiskPrivateWorkspaces(t *testing.T) {
	ctx := t.Context()
	files := map[string]gitFile{
		"original": {data: "public\n"}, "gone": {data: "public\n"}, "dir/shared": {data: "public\n"},
	}
	cacheRoot := t.TempDir()
	makeProvider := func(cache *snapshot.DiskCache) *world {
		return newWorld(t, files, files, worldOptions{limits: diskConfig(t, cache, "team", "github")})
	}
	// Share the disk cache only. The two callers have distinct SCM clients,
	// grants, in-memory caches and private attachments.
	cache := openDisk(t, cacheRoot, 1<<20)
	w, peer := makeProvider(cache), makeProvider(cache)
	open := func(w *world, s *vfs.State) *vfs.FS {
		if s == nil {
			s = vfs.NewState()
			s.Mounts["/work"] = vfs.Mount{Provider: "gh", Repository: "repo", Commit: w.pin, Branch: "main"}
			s.Cwd = "/work"
		}
		f, err := vfs.Open(s, map[string]scm.Provider{"gh": w.provider})
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	a, b := open(w, nil), open(peer, nil)
	run := func(f *vfs.FS, script, want string) {
		t.Helper()
		var out, diag bytes.Buffer
		rc, err := shell.New().Run(ctx, f, script, &out, &diag)
		if rc != 0 || err != nil || out.String() != want || diag.Len() != 0 {
			t.Errorf("%q got %d %v out %q err %q, want %q", script, rc, err, out.String(), diag.String(), want)
		}
	}
	run(a, "rg -l public | sort", "dir/shared\ngone\noriginal\n")
	run(a, "echo confidential > original; rm gone; git add -A; git commit -m private > /dev/null; echo confidential > new; git add new; echo confidential > scratch", "")
	run(a, "echo '/new' > .ignore", "")
	if err := b.WriteLink(ctx, "escape", []byte("../../agent-a/new"), fs.ModeSymlink|0777); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/agent-a/new", "../agent-a/new", "escape", "escape/new", "escape/../new", cacheRoot} {
		if _, err := b.ReadFile(ctx, p); err == nil {
			t.Errorf("read outside workspace via %q", p)
		}
	}
	checkPrivate := func(f *vfs.FS) {
		run(f, "rg -n confidential | sort; cat < new; ls -1", "original:1:confidential\nscratch:1:confidential\nconfidential\ndir\nnew\noriginal\nscratch\n")
		run(f, "grep -rn confidential | sort", "new:1:confidential\noriginal:1:confidential\nscratch:1:confidential\n")
		run(f, "git status --short", "A  new\n?? .ignore\n?? scratch\n")
	}
	var wg sync.WaitGroup
	wg.Go(func() { checkPrivate(a) })
	wg.Go(func() {
		run(b, "rg -n public | sort; cat original; ls -1", "dir/shared:1:public\ngone:1:public\noriginal:1:public\npublic\ndir\nescape\ngone\noriginal\n")
		run(b, "rg -q confidential .; echo $?; echo other > new; cat new", "1\nother\n")
		run(b, "git status --short", "?? escape\n?? new\n")
	})
	wg.Wait()
	a.State.Prune()
	saved, err := vfs.EncodeState(a.State, 32<<20)
	if err != nil {
		t.Fatal(err)
	}
	packs := diskPacks(t, cacheRoot)
	if len(packs) != 1 || peer.fetches.Load() != 0 || peer.base.reads != 0 {
		t.Fatalf("expected one shared pack, got %d packs, %d peer downloads and %d provider reads", len(packs), peer.fetches.Load(), peer.base.reads)
	}
	for _, file := range packs {
		data, err := os.ReadFile(file)
		if err != nil || bytes.Contains(data, []byte("confidential")) || bytes.Contains(data, []byte("private")) {
			t.Fatalf("private data in %s: %v", file, err)
		}
	}
	restored, err := vfs.DecodeState(saved, 32<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := cache.Close(); err != nil {
		t.Fatal(err)
	}
	fresh := makeProvider(openDisk(t, t.TempDir(), 1<<20))
	checkPrivate(open(fresh, restored))
	if w.fetches.Load() != 1 || fresh.fetches.Load() != 1 {
		t.Fatalf("downloads %d, restored %d", w.fetches.Load(), fresh.fetches.Load())
	}
}

// Pause a cold fetch while a second wrapper waits for the same snapshot.
// Revoke a grant in that interval, independently on the leader and waiter.
func TestDiskRevocationDuringFill(t *testing.T) {
	for _, revoke := range []string{"leader", "waiter"} {
		t.Run(revoke, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				dir := t.TempDir()
				d := openDisk(t, dir, 1<<20)
				files := map[string]gitFile{"a": {data: "public"}}
				body, id := archiveOf(t, files), gitTree(files).root
				started, finish := make(chan struct{}), make(chan struct{})
				var downloads atomic.Int32
				var revoked atomic.Bool
				prepare := func(who string) <-chan error {
					cfg := diskConfig(t, d, "team", "github")
					cfg.Authorize = func(context.Context, string) error {
						if who == revoke && revoked.Load() {
							return fs.ErrPermission
						}
						return nil
					}
					cfg.FetchArchive = func(context.Context, string, string) (snapshot.Archive, error) {
						if downloads.Add(1) == 1 {
							close(started)
							<-finish
						}
						return snapshot.Archive{TreeID: id, StripTopLevel: true, Body: io.NopCloser(bytes.NewReader(body))}, nil
					}
					p := snapshot.New(scm.NewMemory(), cfg)
					done := make(chan error, 1)
					go func() {
						done <- p.(scm.SearchPreparer).PrepareSearch(t.Context(), "repo", "pin")
					}()
					return done
				}
				first := prepare("leader")
				<-started
				second := prepare("waiter")
				synctest.Wait()
				revoked.Store(true)
				close(finish)
				for who, err := range map[string]error{"leader": <-first, "waiter": <-second} {
					if who == revoke && !errors.Is(err, fs.ErrPermission) || who != revoke && err != nil {
						t.Errorf("%s returned %v", who, err)
					}
				}
				want := int32(1)
				if revoke == "leader" {
					// Discard the unpublishable fetch. The authorized session
					// retries with its own provider.
					want = 2
				}
				if downloads.Load() != want || len(diskPacks(t, dir)) != 1 {
					t.Errorf("downloads = %d, want %d and one completed pack", downloads.Load(), want)
				}
			})
		})
	}
}

func TestDiskPrivateDirectory(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "agentfs-snapshots-v1")
	if err := os.Symlink(t.TempDir(), sub); err != nil {
		t.Fatal(err)
	}
	if cache, err := snapshot.NewDiskCache(dir, 1<<20); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("symlinked cache directory: %v, %v", cache, err)
	}
	dir = t.TempDir()
	sub = filepath.Join(dir, "agentfs-snapshots-v1")
	if err := os.Mkdir(sub, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sub, 0755); err != nil {
		t.Fatal(err)
	}
	if cache, err := snapshot.NewDiskCache(dir, 1<<20); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("world-readable cache directory: %v, %v", cache, err)
	}
}

func TestDiskPackBoundToScope(t *testing.T) {
	dir := t.TempDir()
	d := openDisk(t, dir, 1<<20)
	files := map[string]gitFile{"file": {data: "source"}}
	cfg := diskConfig(t, d, "one", "github")
	newWorld(t, files, files, worldOptions{limits: cfg}).prepare(t)
	source := diskPacks(t, dir)[0]
	cfg = diskConfig(t, d, "two", "github")
	newWorld(t, files, files, worldOptions{limits: cfg}).prepare(t)
	// Substitute a fully valid pack from the other domain. Even though the
	// repository, commit and bytes are identical, this must force a rebuild.
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range diskPacks(t, dir) {
		if file != source {
			if err := os.WriteFile(file, data, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	var reports int
	cfg.DiskError = func(error) { reports++ }
	w := newWorld(t, files, files, worldOptions{limits: cfg})
	w.prepare(t)
	if reports != 1 || w.fetches.Load() != 1 || w.readFile(t, "file") != "source" {
		t.Fatalf("swapped pack: %d reports, %d downloads", reports, w.fetches.Load())
	}
}

func TestDiskSmallerWrapper(t *testing.T) {
	dir := t.TempDir()
	d := openDisk(t, dir, 1<<20)
	files := map[string]gitFile{"one": {data: "first"}, "two": {data: "second"}}
	cfg := diskConfig(t, d, "team", "github")
	newWorld(t, files, files, worldOptions{limits: cfg}).prepare(t)
	for _, limit := range []string{"entry", "count", "memory"} {
		t.Run(limit, func(t *testing.T) {
			small := cfg
			switch limit {
			case "entry":
				small.MaxEntryBytes = 1
			case "count":
				small.MaxEntries = 1
			case "memory":
				small.MaxCacheBytes = 64
			}
			var reports int
			small.DiskError = func(error) { reports++ }
			w := newWorld(t, files, files, worldOptions{limits: small})
			w.prepare(t)
			for range 5 {
				for name, file := range files {
					if w.readFile(t, name) != file.data {
						t.Fatalf("incorrect fallback for %s", name)
					}
				}
			}
			if reports != 1 || w.base.reads == 0 {
				t.Errorf("limit reported %d times, %d fallback reads", reports, w.base.reads)
			}
		})
	}
	// The pack still fits a different wrapper and should remain reusable.
	large := newWorld(t, files, files, worldOptions{limits: cfg})
	large.prepare(t)
	if large.readFile(t, "one") != "first" || large.fetches.Load() != 0 || large.base.reads != 0 {
		t.Fatal("a smaller wrapper evicted the shared pack")
	}
}
