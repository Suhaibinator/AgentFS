package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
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
	if err := runGit(ctx, &Call{FS: filesystem, Args: args, Stdout: &out, Stderr: io.Discard}); err != nil {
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
	if err := runGit(ctx, &Call{FS: filesystem, Args: []string{"checkout", "main"}, Stdout: &out, Stderr: io.Discard}); err == nil {
		t.Fatal("dirty checkout succeeded")
	}
	gitRun(t, ctx, filesystem, "add", ".")
	gitRun(t, ctx, filesystem, "commit", "-m", "local")
	if _, err := provider.Publish(ctx, "project", "other", initial, []scm.Change{{Path: "remote.txt", Data: []byte("remote")}}, "remote"); err != nil {
		t.Fatal(err)
	}
	err := runGit(ctx, &Call{FS: filesystem, Args: []string{"push"}, Stdout: &out, Stderr: io.Discard})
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

func TestGitStatusReportsRecreatedPathAfterStagedDeletion(t *testing.T) {
	ctx := context.Background()
	filesystem, _, _ := gitFixture(t)
	if err := filesystem.Remove(ctx, "file.txt", false); err != nil {
		t.Fatal(err)
	}
	gitRun(t, ctx, filesystem, "add", "file.txt")
	var out bytes.Buffer
	if err := runGit(ctx, &Call{FS: filesystem, Args: []string{"add", "file.txt"}, Stdout: &out, Stderr: io.Discard}); err == nil {
		t.Fatal("missing path that was removed from the index matched again")
	}
	for _, name := range []string{"file.txt", "a b", "with\ttab"} {
		if err := filesystem.WriteFile(ctx, name, []byte("new")); err != nil {
			t.Fatal(err)
		}
	}
	want := "D  file.txt\n?? \"a b\"\n?? file.txt\n?? \"with\\ttab\"\n"
	if got := gitRun(t, ctx, filesystem, "status", "--short"); got != want {
		t.Errorf("status = %q, want %q", got, want)
	}
	if got := gitRun(t, ctx, filesystem, "diff"); got != "" {
		t.Errorf("working diff includes an untracked file: %q", got)
	}
	gitRun(t, ctx, filesystem, "add", "--all", "file.txt")
	if got := gitRun(t, ctx, filesystem, "status", "--porcelain"); got != "M  file.txt\n?? \"a b\"\n?? \"with\\ttab\"\n" {
		t.Errorf("status after restaging = %q", got)
	}
}

func TestGitReportsFileTypeChange(t *testing.T) {
	ctx := context.Background()
	filesystem, provider, initial := gitFixture(t)
	tip, err := provider.Publish(ctx, "project", "main", initial, []scm.Change{
		{Path: "link", Mode: fs.ModeSymlink, Data: []byte("file.txt")},
	}, "add link")
	if err != nil {
		t.Fatal(err)
	}
	mount := filesystem.State.Mounts["/project"]
	mount.Commit = tip
	filesystem.State.Mounts["/project"] = mount
	if err := filesystem.Remove(ctx, "link", false); err != nil {
		t.Fatal(err)
	}
	if err := filesystem.WriteFile(ctx, "link", []byte("file.txt")); err != nil {
		t.Fatal(err)
	}
	if got := gitRun(t, ctx, filesystem, "status", "--short"); got != " T link\n" {
		t.Errorf("working status = %q", got)
	}
	gitRun(t, ctx, filesystem, "add", "link")
	if got := gitRun(t, ctx, filesystem, "status", "--short"); got != "T  link\n" {
		t.Errorf("staged status = %q", got)
	}
	diff := gitRun(t, ctx, filesystem, "diff", "--cached")
	if !strings.Contains(diff, "deleted file mode 120000") || !strings.Contains(diff, "new file mode 100644") {
		t.Errorf("staged diff = %q", diff)
	}
}

func TestGitDiffSeparatesDistantEdits(t *testing.T) {
	ctx := context.Background()
	filesystem, _, _ := gitFixture(t)
	var initial strings.Builder
	for i := 1; i <= 24; i++ {
		fmt.Fprintf(&initial, "line %d\n", i)
	}
	if err := filesystem.WriteFile(ctx, "file.txt", []byte(initial.String())); err != nil {
		t.Fatal(err)
	}
	gitRun(t, ctx, filesystem, "add", "file.txt")
	info := gitRun(t, ctx, filesystem, "commit", "-m", "First subject line\nSecond subject line\n\nBody")
	if !strings.Contains(info, "First subject line Second subject line\n") {
		t.Errorf("commit output = %q", info)
	}
	if got := gitRun(t, ctx, filesystem, "log", "--oneline", "-1"); !strings.Contains(got, "First subject line Second subject line\n") {
		t.Errorf("log output = %q", got)
	}
	changed := strings.NewReplacer("line 2\n", "second\n", "line 23\n", "second to last\n").Replace(initial.String())
	if err := filesystem.WriteFile(ctx, "file.txt", []byte(changed)); err != nil {
		t.Fatal(err)
	}
	want := "diff --git a/file.txt b/file.txt\nindex 7650e76..189abd1 100644\n--- a/file.txt\n+++ b/file.txt\n" +
		"@@ -1,5 +1,5 @@\n line 1\n-line 2\n+second\n line 3\n line 4\n line 5\n" +
		"@@ -20,5 +20,5 @@ line 19\n line 20\n line 21\n line 22\n-line 23\n+second to last\n line 24\n"
	if got := gitRun(t, ctx, filesystem, "diff"); got != want {
		t.Errorf("diff = %q, want %q", got, want)
	}
}

func TestGitPathFormsFromSubdirectory(t *testing.T) {
	ctx := context.Background()
	filesystem, _, _ := gitFixture(t)
	filesystem.State.Cwd = "/project/dir"
	for ref, want := range map[string]string{
		"HEAD:file.txt":    "base\n",
		"HEAD:./file.txt":  "old\n",
		"HEAD:../file.txt": "base\n",
	} {
		if got := gitRun(t, ctx, filesystem, "show", ref); got != want {
			t.Errorf("show %s = %q, want %q", ref, got, want)
		}
	}
	if err := filesystem.WriteFile(ctx, "file.txt", []byte("changed")); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "file.txt/"},
		{"add", "file.txt", "file.txt/."},
		{"show", "HEAD:./file.txt/"},
		{"show", "HEAD:dir/../file.txt"},
	} {
		var out bytes.Buffer
		if err := runGit(ctx, &Call{FS: filesystem, Args: args, Stdout: &out, Stderr: io.Discard}); err == nil {
			t.Errorf("git %v unexpectedly succeeded", args)
		}
	}
	if got := gitRun(t, ctx, filesystem, "status", "--porcelain"); got != " M dir/file.txt\n" {
		t.Errorf("status = %q", got)
	}
}

func TestGitRejectsUnsupportedArgumentsWithUsage(t *testing.T) {
	ctx := context.Background()
	filesystem, _, _ := gitFixture(t)
	if err := filesystem.WriteFile(ctx, "file.txt", []byte("working")); err != nil {
		t.Fatal(err)
	}
	gitRun(t, ctx, filesystem, "add", "file.txt")
	for _, tc := range []struct {
		args     []string
		rejected string
		want     string
	}{
		{[]string{"--no-pager", "status"}, "--no-pager", "git status --short"},
		{[]string{"reset", "--hard"}, "reset", "git status --short"},
		{[]string{"status", "--ignored"}, "--ignored", "git status --short"},
		{[]string{"diff", "--external-diff"}, "--external-diff", "git diff [--cached"},
		{[]string{"log", "--all"}, "--all", "git log --oneline -n 5"},
		{[]string{"show", "--stat"}, "--stat", "git show HEAD"},
		{[]string{"show", ":file.txt"}, ":file.txt", "git diff --cached"},
		{[]string{"show", "HEAD~1"}, "HEAD~1", "git log -n 5"},
		{[]string{"branch", "-a"}, "-a", "git branch --list"},
		{[]string{"checkout", "-b", "new"}, "-b", "git checkout <branch>"},
		{[]string{"switch", "-c", "new"}, "-c", "git switch <branch>"},
		{[]string{"checkout", "main", "--", "file.txt"}, "file.txt", "git checkout <branch>"},
		{[]string{"tag", "-n"}, "-n", "git tag -l"},
		{[]string{"add", "-u"}, "-u", "git add <path>"},
		{[]string{"add", "--", ":(glob)file.txt"}, ":(glob)file.txt", "git add <path>"},
		{[]string{"commit", "--amend"}, "--amend", "git commit -m message"},
		{[]string{"push", "--force"}, "--force", "git push"},
	} {
		var out bytes.Buffer
		err := runGit(ctx, &Call{FS: filesystem, Args: tc.args, Stdout: &out, Stderr: io.Discard})
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), tc.rejected) || out.Len() != 0 {
			t.Errorf("git %v returned output %q and error %v, want error with %q and %q", tc.args, out.String(), err, tc.rejected, tc.want)
		}
	}
	if got := gitRun(t, ctx, filesystem, "status", "--short"); got != "M  file.txt\n" {
		t.Errorf("status after rejected commands = %q", got)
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

type branchOnlyProvider struct{ scm.Provider }

func (p branchOnlyProvider) Resolve(ctx context.Context, repo, ref string) (string, error) {
	if strings.HasPrefix(ref, "refs/tags/") {
		return "", fmt.Errorf("no tags: %w", scm.ErrUnsupported)
	}
	return p.Provider.Resolve(ctx, repo, ref)
}

func TestGitShowBranchWithoutTags(t *testing.T) {
	ctx := t.Context()
	ws, provider, _ := gitFixture(t)
	ws, err := vfs.Open(ws.State, map[string]scm.Provider{"memory": branchOnlyProvider{provider}})
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.WriteFile(ctx, "file.txt", []byte("local\n")); err != nil {
		t.Fatal(err)
	}
	gitRun(t, ctx, ws, "add", "file.txt")
	gitRun(t, ctx, ws, "commit", "-m", "local")
	for ref, want := range map[string]string{"HEAD": "local\n", "main": "local\n", "other": "base\n"} {
		if got := gitRun(t, ctx, ws, "show", ref+":file.txt"); got != want {
			t.Errorf("show %s: got %q, want %q", ref, got, want)
		}
	}
}

type gitUnreadableAttributes struct{ scm.Provider }

func (p gitUnreadableAttributes) ReadFile(ctx context.Context, repo, commit, name string) ([]byte, error) {
	if name == ".gitattributes" {
		return nil, fs.ErrPermission
	}
	return p.Provider.ReadFile(ctx, repo, commit, name)
}

func TestGitAttributeReadErrors(t *testing.T) {
	ctx := t.Context()
	ws, provider, first := gitFixture(t)
	mount := ws.State.Mounts["/project"]
	changes := []scm.Change{{Path: ".gitattributes", Data: []byte("file.txt -diff\n")}}
	id, err := provider.Publish(ctx, "project", "main", first, changes, "add attributes")
	if err != nil {
		t.Fatal(err)
	}
	mount.Commit = id
	ws.State.Mounts["/project"] = mount
	ws, err = vfs.Open(ws.State, map[string]scm.Provider{"memory": gitUnreadableAttributes{provider}})
	if err != nil {
		t.Fatal(err)
	}
	attrs := gitRepo{call: &Call{FS: ws}, root: "/project"}.diffAttributes()
	const path = "/project/.gitattributes"
	if _, err := attrs.mode(ctx, "file.txt"); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("working attributes error = %v", err)
	}
	ws.State.Overlay[path] = vfs.Node{Kind: vfs.Delete}
	if _, err := attrs.mode(ctx, "file.txt"); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("base attributes error = %v", err)
	}
	ws.State.Index[path] = vfs.Node{Kind: vfs.File, Ref: "missing"}
	if _, err := attrs.mode(ctx, "file.txt"); err == nil || !strings.Contains(err.Error(), "missing Git blob") {
		t.Errorf("index attributes error = %v", err)
	}
}
