//go:build darwin || linux

package conformance

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/snapshot"
	"github.com/Suhaibinator/AgentFS/vfs"
)

// Capture a real Git tree and tarball before the native script mutates the
// fixture. Keep .git outside the worktree so the oracle sees the same files.
type oracleArchive struct {
	tree string
	body []byte
}

func archiveFixture(t *testing.T, ctx context.Context, base, root string, commit bool) oracleArchive {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) []byte {
		cmd := oracleCommand(t, ctx, base, git, args...)
		cmd.Dir = root
		cmd.Env = []string{"HOME=" + base, "GIT_CONFIG_NOSYSTEM=1", "GIT_DIR=" + filepath.Join(base, "git"), "GIT_WORK_TREE=" + root, "LC_ALL=C"}
		boundOracleProcess(cmd)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return out
	}
	run("init", "-q", "-b", "main", "--object-format=sha1")
	run("add", "-f", "--all")
	if commit {
		run("-c", "user.name=Test", "-c", "user.email=test@example.test", "commit", "-qm", "fixture")
	}
	tree := strings.TrimSpace(string(run("write-tree")))
	return oracleArchive{tree, run("archive", "--format=tar.gz", "--prefix=work/", tree)}
}

// Every mode starts with a fresh provider and an identical session. For
// warm, reopen from disk with no in-memory snapshot. For evicted, shrink
// the budget below one pack before reopening to force a real eviction.
func (a oracleArchive) install(t *testing.T, ctx context.Context, mode string, virtual *vfs.FS, providers map[string]scm.Provider, prime bool) {
	t.Helper()
	root := t.TempDir()
	open := func(budget int64) *snapshot.DiskCache {
		d, err := snapshot.NewDiskCache(root, budget)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := d.Close(); err != nil {
				t.Error(err)
			}
		})
		return d
	}
	downloads := 0
	wrap := func(d *snapshot.DiskCache) scm.Provider {
		scope, err := d.Scope("team", "fixture")
		if err != nil {
			t.Fatal(err)
		}
		return snapshot.New(providers["fixture"], snapshot.Config{
			Disk:      scope,
			Authorize: func(context.Context, string) error { return nil },
			FetchArchive: func(_ context.Context, repo, commit string) (snapshot.Archive, error) {
				if repo != "fixture" || commit != virtual.State.Mounts["/work"].Commit {
					t.Error("unexpected fixture revision")
				}
				downloads++
				return snapshot.Archive{Body: io.NopCloser(bytes.NewReader(a.body)), TreeID: a.tree, Prefix: "work"}, nil
			},
			DiskError: func(err error) { t.Error(err) },
			Rejected:  func(_, _ string, err error) { t.Error(err) },
		})
	}
	const budget = 1 << 20
	if mode != "cold" {
		d := open(budget)
		if err := wrap(d).(scm.SearchPreparer).PrepareSearch(ctx, "fixture", virtual.State.Mounts["/work"].Commit); err != nil {
			t.Fatal(err)
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		if mode == "evicted" {
			if err := open(1).Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
	providers["fixture"] = wrap(open(budget))
	if mode == "warm" || prime {
		want := 1
		if mode == "evicted" {
			want++
		}
		t.Cleanup(func() {
			if downloads != want {
				t.Errorf("%s fixture made %d downloads, want %d", mode, downloads, want)
			}
		})
	}
}

// Apply the denial outside of the snapshot wrapper so an otherwise warm
// fixture cannot bypass the host's current read policy.
type deniedFile struct {
	scm.Provider
	path string
}

func (d deniedFile) ReadFile(ctx context.Context, repo, commit, name string) ([]byte, error) {
	if name == d.path {
		return nil, fs.ErrPermission
	}
	return d.Provider.ReadFile(ctx, repo, commit, name)
}

func (d deniedFile) PrepareSearch(ctx context.Context, repo, commit string) error {
	if p, ok := d.Provider.(scm.SearchPreparer); ok {
		return p.PrepareSearch(ctx, repo, commit)
	}
	return nil
}
