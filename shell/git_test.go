package shell

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

func gitFixture(t *testing.T) (*vfs.FS, *scm.Memory, string) {
	t.Helper()
	provider := scm.NewMemory()
	id, err := provider.Seed("project", "main", map[string][]byte{"file.txt": []byte("base\n"), "dir/file.txt": []byte("old\n")})
	if err != nil {
		t.Fatal(err)
	}
	if err := provider.CreateBranch("project", "other", id); err != nil {
		t.Fatal(err)
	}
	state := vfs.NewState()
	state.Mounts["/project"] = vfs.Mount{Provider: "memory", Repository: "project", Commit: id, Branch: "main"}
	state.Cwd = "/project"
	filesystem, err := vfs.Open(state, map[string]scm.Provider{"memory": provider})
	if err != nil {
		t.Fatal(err)
	}
	return filesystem, provider, id
}

func gitRun(t *testing.T, ctx context.Context, filesystem *vfs.FS, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	if err := runGit(ctx, &Call{FS: filesystem, Args: args, Stdout: &out}); err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	if err := filesystem.State.Validate(); err != nil {
		t.Fatalf("git %v left invalid state: %v", args, err)
	}
	return out.String()
}

func TestGitStagesSnapshotAndPushesCommit(t *testing.T) {
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	ctx := scm.WithCommitTime(context.Background(), created)
	filesystem, provider, initial := gitFixture(t)
	write := func(data string) {
		t.Helper()
		if err := filesystem.WriteFile(ctx, "file.txt", []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	write("staged\n")
	gitRun(t, ctx, filesystem, "add", "file.txt")
	write("working\n")
	if got := gitRun(t, ctx, filesystem, "status", "--short"); got != "MM file.txt\n" {
		t.Errorf("status = %q", got)
	}
	if got := gitRun(t, ctx, filesystem, "diff", "--cached"); !strings.Contains(got, "-base\n+staged\n") {
		t.Errorf("staged diff = %q", got)
	}
	if got := gitRun(t, ctx, filesystem, "diff"); !strings.Contains(got, "-staged\n+working\n") {
		t.Errorf("working diff = %q", got)
	}
	gitRun(t, ctx, filesystem, "commit", "-m", "stage first")
	if got := filesystem.State.Pending["/project"][0].CreatedAt; !got.Equal(created) {
		t.Errorf("timestamp = %v, want %v", got, created)
	}
	if tip, err := provider.Resolve(ctx, "project", "main"); err != nil || tip != initial {
		t.Fatalf("remote moved before push: %q %v", tip, err)
	}
	if got := gitRun(t, ctx, filesystem, "show", "HEAD:file.txt"); got != "staged\n" {
		t.Errorf("show = %q", got)
	}
	gitRun(t, ctx, filesystem, "push")
	tip, err := provider.Resolve(ctx, "project", "main")
	if err != nil || tip == initial {
		t.Fatalf("push did not advance remote: %q %v", tip, err)
	}
	data, err := provider.ReadFile(ctx, "project", tip, "file.txt")
	if err != nil || string(data) != "staged\n" {
		t.Fatalf("pushed contents = %q, %v", data, err)
	}
	if got := gitRun(t, ctx, filesystem, "status", "--short"); got != " M file.txt\n" {
		t.Errorf("status after push = %q", got)
	}
}

func TestGitConflictingPushPreservesPendingCommit(t *testing.T) {
	ctx := context.Background()
	filesystem, provider, initial := gitFixture(t)
	gitRun(t, ctx, filesystem, "checkout", "other")
	if err := filesystem.WriteFile(ctx, "new.txt", []byte("local")); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runGit(ctx, &Call{FS: filesystem, Args: []string{"checkout", "main"}, Stdout: &out}); err == nil {
		t.Fatal("dirty checkout succeeded")
	}
	gitRun(t, ctx, filesystem, "add", ".")
	gitRun(t, ctx, filesystem, "commit", "-m", "local")
	if _, err := provider.Publish(ctx, "project", "other", initial, []scm.Change{{Path: "remote.txt", Data: []byte("remote")}}, "remote"); err != nil {
		t.Fatal(err)
	}
	err := runGit(ctx, &Call{FS: filesystem, Args: []string{"push"}, Stdout: &out})
	if !errors.Is(err, scm.ErrConflict) {
		t.Fatalf("push error = %v", err)
	}
	if len(filesystem.State.Pending["/project"]) != 1 || filesystem.State.Mounts["/project"].Commit != initial {
		t.Fatal("push conflict changed local commit state")
	}
}

func TestGitStagesRecursiveDeletion(t *testing.T) {
	ctx := context.Background()
	filesystem, provider, _ := gitFixture(t)
	if err := filesystem.Remove(ctx, "dir", true); err != nil {
		t.Fatal(err)
	}
	gitRun(t, ctx, filesystem, "add", "dir")
	if got := gitRun(t, ctx, filesystem, "status", "-s"); got != "D  dir/file.txt\n" {
		t.Fatalf("status = %q", got)
	}
	gitRun(t, ctx, filesystem, "commit", "-m", "remove tree")
	gitRun(t, ctx, filesystem, "push")
	tip, err := provider.Resolve(ctx, "project", "main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.ReadDir(ctx, "project", tip, "dir"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected remote directory to be absent, got %v", err)
	}
}

func TestGitPreservesRemovalOfStagedAddition(t *testing.T) {
	ctx := context.Background()
	filesystem, _, _ := gitFixture(t)
	if err := filesystem.WriteFile(ctx, "new.txt", []byte("staged")); err != nil {
		t.Fatal(err)
	}
	gitRun(t, ctx, filesystem, "add", "new.txt")
	if err := filesystem.Remove(ctx, "new.txt", false); err != nil {
		t.Fatal(err)
	}
	gitRun(t, ctx, filesystem, "commit", "-m", "commit staged file")
	if data := gitRun(t, ctx, filesystem, "show", "HEAD:new.txt"); data != "staged" {
		t.Fatalf("committed contents = %q", data)
	}
	if _, err := filesystem.Stat(ctx, "new.txt"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expected working-tree file to remain absent, got %v", err)
	}
	if got := gitRun(t, ctx, filesystem, "status", "--short"); got != " D new.txt\n" {
		t.Fatalf("status = %q", got)
	}
}

func TestGitStagesSymlinkRemovalAsGitObject(t *testing.T) {
	ctx := context.Background()
	filesystem, provider, initial := gitFixture(t)
	tip, err := provider.Publish(ctx, "project", "main", initial, []scm.Change{
		{Path: "alias", Mode: fs.ModeSymlink, Data: []byte("file.txt")},
	}, "add a symlink")
	if err != nil {
		t.Fatal(err)
	}
	mount := filesystem.State.Mounts["/project"]
	mount.Commit = tip
	filesystem.State.Mounts["/project"] = mount
	if err := filesystem.Remove(ctx, "alias", false); err != nil {
		t.Fatal(err)
	}
	gitRun(t, ctx, filesystem, "add", "alias")
	diff := gitRun(t, ctx, filesystem, "diff", "--cached")
	if !strings.Contains(diff, "deleted file mode 120000\n") || !strings.Contains(diff, "-file.txt\n") {
		t.Fatalf("symlink diff = %q", diff)
	}
}

func TestGitStagesAncestorFileReplacedByDirectory(t *testing.T) {
	ctx := context.Background()
	filesystem, provider, _ := gitFixture(t)
	if err := filesystem.Remove(ctx, "file.txt", false); err != nil {
		t.Fatal(err)
	}
	if err := filesystem.Mkdir(ctx, "file.txt", false); err != nil {
		t.Fatal(err)
	}
	if err := filesystem.WriteFile(ctx, "file.txt/child", []byte("child")); err != nil {
		t.Fatal(err)
	}
	gitRun(t, ctx, filesystem, "add", "file.txt/child")
	gitRun(t, ctx, filesystem, "commit", "-m", "replace file with a directory")
	gitRun(t, ctx, filesystem, "push")
	tip, err := provider.Resolve(ctx, "project", "main")
	if err != nil {
		t.Fatal(err)
	}
	if data, err := provider.ReadFile(ctx, "project", tip, "file.txt/child"); err != nil || string(data) != "child" {
		t.Fatalf("pushed contents = %q, %v", data, err)
	}
}

func TestGitAddingMissingChildDoesNotStageReplacingParent(t *testing.T) {
	ctx := context.Background()
	filesystem, provider, _ := gitFixture(t)
	if err := filesystem.Mkdir(ctx, "new", false); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"new/a", "new/b"} {
		if err := filesystem.WriteFile(ctx, p, []byte(p)); err != nil {
			t.Fatal(err)
		}
	}
	gitRun(t, ctx, filesystem, "add", "new")
	if err := filesystem.Remove(ctx, "new", true); err != nil {
		t.Fatal(err)
	}
	if err := filesystem.WriteFile(ctx, "new", []byte("replacement")); err != nil {
		t.Fatal(err)
	}
	gitRun(t, ctx, filesystem, "add", "new/a")
	if _, ok := filesystem.State.Index["/project/new"]; ok {
		t.Fatal("selected removal staged its parent replacement")
	}
	gitRun(t, ctx, filesystem, "commit", "-m", "stage one child")
	gitRun(t, ctx, filesystem, "push")
	tip, err := provider.Resolve(ctx, "project", "main")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := provider.ReadFile(ctx, "project", tip, "new/b"); err != nil || string(got) != "new/b" {
		t.Fatalf("pushed sibling = %q, %v", got, err)
	}
}
