package shell

import (
	"context"
	"io"
	"io/fs"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
)

func TestGitCleanMessage(t *testing.T) {
	for _, test := range []struct{ in, want string }{
		{"subject", "subject\n"},
		{"\n\n  lead\t \n", "  lead\n"},
		{"a  \n\n\n\nb\n\n", "a\n\nb\n"},
		{"a\r\nb\f", "a\nb\n"},
		{" \n\t\n", ""},
		{"# kept\n", "# kept\n"},
	} {
		if got := gitCleanMessage(test.in); got != test.want {
			t.Errorf("gitCleanMessage(%q) = %q, want %q", test.in, got, test.want)
		}
	}
}

// Scores were checked against git 2.47 (similarity index in git diff -M).
func TestGitSimilarity(t *testing.T) {
	file := func(data string) gitFile { return gitFile{data: []byte(data), mode: 0o644, found: true} }
	score := func(a, b gitFile) int {
		return gitSimilarity(a, b, gitMinimumScore, func() (map[uint32]int, map[uint32]int) {
			return gitSpanHashes(a.data), gitSpanHashes(b.data)
		}) * 100 / gitMaxScore
	}
	if got := score(file("line1\nline2\nline3\nline4\n"), file("line1\nline2\nline3\nchanged\n")); got != 69 {
		t.Errorf("one changed line of four = %d%%, want 69%%", got)
	}
	if got := score(file("x\n"), file("y\n")); got != 0 {
		t.Errorf("different lines = %d%%, want 0%%", got)
	}
	// Text ignores the CR of CRLF when hashing but not in the file size.
	if got := score(file("a\r\nb\r\n"), file("a\nb\n")); got != 66 {
		t.Errorf("CRLF text = %d%%, want 66%%", got)
	}
	long := strings.Repeat("y", 200) + "\n"
	if got := score(file(long), file(long[:64]+"z"+long[65:])); got >= 100 || got < 50 {
		t.Errorf("one byte change in a long line = %d%%, want a partial match", got)
	}
	if got := score(file("ab\n"), file(strings.Repeat("ab\n", 3))); got != 0 {
		t.Errorf("a file a third the size = %d%%, want 0%% from the size check", got)
	}
	link := gitFile{data: []byte("target"), mode: fs.ModeSymlink, found: true}
	if got := score(link, file("target")); got != 0 {
		t.Errorf("symlink and file = %d%%, want 0%%", got)
	}
}

func TestGitRenamesPairing(t *testing.T) {
	file := func(data string) gitFile { return gitFile{data: []byte(data), mode: 0o644, found: true} }
	deltas := []gitDelta{
		{path: "a0", new: file("zz\n")},
		{path: "d1/f", old: file("1\n2\n3\n4\n")},
		{path: "d2/f", new: file("1\n2\n3\nX\n")},
		{path: "d2/g", new: file("1\n2\n3\n4\n")},
		{path: "other", old: file("1\n2\n3\n4\n")},
		{path: "s1", old: file("same\n")},
		{path: "s2", old: file("same\n")},
		{path: "s2b", new: file("same\n")},
		{path: "s3", new: file("same\n")},
		{path: "z", old: file("zz\n")},
	}
	var got []string
	renamed, skipped, err := gitRenames(context.Background(), deltas)
	if err != nil || skipped {
		t.Fatalf("gitRenames: skipped %v, %v", skipped, err)
	}
	for _, delta := range renamed {
		got = append(got, delta.from+">"+delta.path)
	}
	// Renames take their destination's place; the first unused identical
	// source wins, and d2/f then pairs with the remaining similar source.
	want := "z>a0 other>d2/f d1/f>d2/g s1>s2b s2>s3"
	if strings.Join(got, " ") != want {
		t.Errorf("renames = %q, want %q", strings.Join(got, " "), want)
	}
}

func TestGitIgnoreAndUntrackedDirectories(t *testing.T) {
	ctx := scm.WithCommitTime(context.Background(), time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	filesystem, _, _ := gitFixture(t)
	for _, dir := range []string{"/project/build/deep", "/project/dir/new", "/project/fresh/a", "/project/logs"} {
		if err := filesystem.Mkdir(ctx, dir, true); err != nil {
			t.Fatal(err)
		}
	}
	for name, data := range map[string]string{
		".gitignore": "build/\n*.log\n!keep.log\n", "build/deep/x": "x\n", "a.log": "a\n", "keep.log": "k\n",
		"dir/new/n": "n\n", "dir/.gitignore": "/new/\n", "fresh/a/f": "f\n", "logs/only.log": "o\n", "dir/file.txt": "edit\n",
	} {
		if err := filesystem.WriteFile(ctx, "/project/"+name, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	want := " M dir/file.txt\n?? .gitignore\n?? dir/.gitignore\n?? fresh/\n?? keep.log\n"
	if got := gitRun(t, ctx, filesystem, "status", "--short"); got != want {
		t.Errorf("status = %q, want %q", got, want)
	}
	var out strings.Builder
	err := runGit(ctx, &Call{FS: filesystem, Args: []string{"add", "a.log", "dir/file.txt", "build/deep"}, Stdout: &out, Stderr: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "a.log\nbuild\n") {
		t.Errorf("adding ignored paths = %v, want a report naming a.log and build", err)
	}
	if got := gitRun(t, ctx, filesystem, "status", "--porcelain"); !strings.HasPrefix(got, "M  dir/file.txt\n") {
		t.Errorf("the plain path was not staged: %q", got)
	}
	gitRun(t, ctx, filesystem, "add", "-A")
	want = "A  .gitignore\nA  dir/.gitignore\nM  dir/file.txt\nA  fresh/a/f\nA  keep.log\n"
	if got := gitRun(t, ctx, filesystem, "status", "--short"); got != want {
		t.Errorf("after add -A = %q, want %q", got, want)
	}
	// A directory that replaces a tracked file is not listed as untracked.
	if err := filesystem.Remove(ctx, "/project/file.txt", false); err != nil {
		t.Fatal(err)
	}
	if err := filesystem.Mkdir(ctx, "/project/file.txt", false); err != nil {
		t.Fatal(err)
	}
	if err := filesystem.WriteFile(ctx, "/project/file.txt/inner", []byte("i\n")); err != nil {
		t.Fatal(err)
	}
	if got := gitRun(t, ctx, filesystem, "status", "--short"); !strings.Contains(got, " D file.txt\n") || strings.Contains(got, "file.txt/") {
		t.Errorf("status with a directory in place of a file = %q", got)
	}
}

func TestGitLogShowsAuthorAndDate(t *testing.T) {
	ctx := scm.WithCommitTime(context.Background(), time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	filesystem, _, _ := gitFixture(t)
	if err := filesystem.WriteFile(ctx, "file.txt", []byte("changed\n")); err != nil {
		t.Fatal(err)
	}
	gitRun(t, ctx, filesystem, "add", "file.txt")
	gitRun(t, ctx, filesystem, "commit", "-m", "\n  change  \n\n\nbody\n")
	got := gitRun(t, ctx, filesystem, "log", "-n", "2")
	lines := strings.Split(got, "\n")
	identity := "Author: " + scm.MemoryAuthorName + " <" + scm.MemoryAuthorEmail + ">"
	if len(lines) != 14 || lines[1] != identity || lines[2] != "Date:   Fri Jan 2 03:04:05 2026 +0000" ||
		lines[4] != "      change" || lines[5] != "    " || lines[6] != "    body" || lines[7] != "" ||
		lines[9] != identity || lines[10] != "Date:   Thu Jan 1 00:00:00 1970 +0000" || lines[12] != "    Initial commit" || lines[13] != "" {
		t.Errorf("log = %q", got)
	}
}
