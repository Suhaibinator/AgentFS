package shell

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
)

func TestGitRelativePath(t *testing.T) {
	for _, test := range []struct{ cwd, path, want string }{
		{"/project", "/project/a", "a"},
		{"/project/dir", "/project/dir/a", "a"},
		{"/project/dir", "/project/a", "../a"},
		{"/project/dir/sub", "/project/other/a", "../../other/a"},
		{"/project/dir", "/project/dirx/a", "../dirx/a"},
		{"/", "/project/a", "project/a"},
	} {
		if got := gitRelative(test.cwd, test.path); got != test.want {
			t.Errorf("gitRelative(%q, %q) = %q, want %q", test.cwd, test.path, got, test.want)
		}
	}
}

func TestGitLongStatusAndSubdirectoryPaths(t *testing.T) {
	ctx := scm.WithCommitTime(context.Background(), time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	filesystem, _, _ := gitFixture(t)
	if got := gitRun(t, ctx, filesystem, "status"); got != "On branch main\nYour branch is up to date with 'origin/main'.\n\nnothing to commit, working tree clean\n" {
		t.Errorf("clean status = %q", got)
	}
	for name, data := range map[string]string{"file.txt": "changed\n", "dir/new file": "new\n"} {
		if err := filesystem.WriteFile(ctx, name, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if got := gitRun(t, ctx, filesystem, "status"); got != "On branch main\nYour branch is up to date with 'origin/main'.\n\n"+
		"Changes not staged for commit:\n  (use \"git add <file>...\" to update what will be committed)\n  (use \"git restore <file>...\" to discard changes in working directory)\n\tmodified:   file.txt\n\n"+
		"Untracked files:\n  (use \"git add <file>...\" to include in what will be committed)\n\tdir/new file\n\n"+
		"no changes added to commit (use \"git add\" and/or \"git commit -a\")\n" {
		t.Errorf("dirty status = %q", got)
	}
	gitRun(t, ctx, filesystem, "add", "file.txt")
	gitRun(t, ctx, filesystem, "commit", "-m", "one")
	gitRun(t, ctx, filesystem, "add", "-A")
	gitRun(t, ctx, filesystem, "commit", "-m", "two")
	filesystem.State.Cwd = "/project/dir"
	if err := filesystem.Remove(ctx, "/project/file.txt", false); err != nil {
		t.Fatal(err)
	}
	if got := gitRun(t, ctx, filesystem, "status"); got != "On branch main\nYour branch is ahead of 'origin/main' by 2 commits.\n  (use \"git push\" to publish your local commits)\n\n"+
		"Changes not staged for commit:\n  (use \"git add/rm <file>...\" to update what will be committed)\n  (use \"git restore <file>...\" to discard changes in working directory)\n\tdeleted:    ../file.txt\n\n"+
		"no changes added to commit (use \"git add\" and/or \"git commit -a\")\n" {
		t.Errorf("ahead status = %q", got)
	}
	if got := gitRun(t, ctx, filesystem, "status", "-s"); got != " D ../file.txt\n" {
		t.Errorf("short status = %q", got)
	}
	if got := gitRun(t, ctx, filesystem, "status", "--porcelain"); got != " D file.txt\n" {
		t.Errorf("porcelain status = %q", got)
	}
	if got := gitRun(t, ctx, filesystem, "show", "main:file.txt"); got != "changed\n" {
		t.Errorf("show branch = %q", got)
	}
	if got := gitRun(t, ctx, filesystem, "show", "HEAD:./"); got != "tree HEAD:./\n\nfile.txt\nnew file\n" {
		t.Errorf("show local tree = %q", got)
	}
}

func TestGitShowTreeAfterLocalDeletes(t *testing.T) {
	ctx := scm.WithCommitTime(context.Background(), time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	filesystem, _, _ := gitFixture(t)
	if got := gitRun(t, ctx, filesystem, "show", "HEAD:"); got != "tree HEAD:\n\ndir/\nfile.txt\n" {
		t.Errorf("root tree = %q", got)
	}
	if err := filesystem.Remove(ctx, "/project/dir/file.txt", false); err != nil {
		t.Fatal(err)
	}
	if err := filesystem.WriteFile(ctx, "dir-x", []byte("x\n")); err != nil {
		t.Fatal(err)
	}
	gitRun(t, ctx, filesystem, "add", "-A")
	gitRun(t, ctx, filesystem, "commit", "-m", "remove dir")
	if got := gitRun(t, ctx, filesystem, "show", "HEAD:"); got != "tree HEAD:\n\ndir-x\nfile.txt\n" {
		t.Errorf("tree after delete = %q", got)
	}
	for _, spec := range []string{"HEAD:dir", "HEAD:file.txt/", "HEAD:."} {
		if err := runGit(ctx, &Call{FS: filesystem, Args: []string{"show", spec}, Stdout: &strings.Builder{}, Stderr: io.Discard}); err == nil {
			t.Errorf("git show %s unexpectedly succeeded", spec)
		}
	}
}

func TestGitLogPrintsWholeHistory(t *testing.T) {
	ctx := scm.WithCommitTime(context.Background(), time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	filesystem, provider, id := gitFixture(t)
	for i := range gitLogPage*2 + 3 {
		var err error
		id, err = provider.Publish(ctx, "project", "main", id, []scm.Change{{Path: "file.txt", Data: fmt.Append(nil, i)}}, fmt.Sprintf("remote %d", i))
		if err != nil {
			t.Fatal(err)
		}
	}
	mount := filesystem.State.Mounts["/project"]
	mount.Commit = id
	filesystem.State.Mounts["/project"] = mount
	lines := strings.Split(strings.TrimSuffix(gitRun(t, ctx, filesystem, "log", "--oneline"), "\n"), "\n")
	if len(lines) != gitLogPage*2+4 || !strings.HasSuffix(lines[0], " remote 130") || !strings.HasSuffix(lines[len(lines)-2], " remote 0") {
		t.Errorf("log printed %d lines: first %q last %q", len(lines), lines[0], lines[len(lines)-1])
	}
	seen := make(map[string]bool)
	for _, line := range lines {
		if seen[line] {
			t.Fatalf("duplicate log line %q", line)
		}
		seen[line] = true
	}
	if got := gitRun(t, ctx, filesystem, "log", "-n2", "--oneline"); strings.Count(got, "\n") != 2 {
		t.Errorf("log -n2 = %q", got)
	}
}
