package shell

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

// gitMergeFixture merges a feature branch into main and checks out the merge.
// result holds the merge's changes to main's tree.
func gitMergeFixture(t *testing.T, ctx context.Context, main, feature, result []scm.Change) (filesystem *vfs.FS, first, second string) {
	t.Helper()
	filesystem, provider, base := gitFixture(t)
	second, err := provider.Publish(ctx, "project", "other", base, feature, "feature edit")
	if err != nil {
		t.Fatal(err)
	}
	first, err = provider.Publish(ctx, "project", "main", base, main, "main edit")
	if err != nil {
		t.Fatal(err)
	}
	merge, err := provider.PublishMerge(ctx, "project", "main", []string{first, second}, result, "Merge feature")
	if err != nil {
		t.Fatal(err)
	}
	mount := filesystem.State.Mounts["/project"]
	mount.Commit = merge
	filesystem.State.Mounts["/project"] = mount
	return filesystem, first, second
}

func TestGitMergeCommitHeader(t *testing.T) {
	ctx := scm.WithCommitTime(context.Background(), time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	feature := []scm.Change{{Path: "file.txt", Data: []byte("feature\n")}}
	filesystem, first, second := gitMergeFixture(t, ctx, []scm.Change{{Path: "dir/file.txt", Data: []byte("main\n")}}, feature, feature)
	merge := "Merge: " + gitAbbrev(first) + " " + gitAbbrev(second) + "\n"
	log := gitRun(t, ctx, filesystem, "log", "-n", "1")
	if lines := strings.SplitAfter(log, "\n"); len(lines) < 2 || lines[1] != merge {
		t.Errorf("log = %q, want %q on its second line", log, merge)
	}
	if got := gitRun(t, ctx, filesystem, "log", "--oneline", "-n", "1"); strings.Contains(got, "Merge:") || !strings.HasSuffix(got, " Merge feature\n") {
		t.Errorf("log --oneline = %q", got)
	}
	// A clean merge has an empty combined diff, so git show prints no patch.
	// The message still ends with a blank line.
	show := gitRun(t, ctx, filesystem, "show", "HEAD")
	if show != log+"\n" {
		t.Errorf("show = %q, want the log entry %q and a blank line", show, log)
	}
}

func TestGitShowMergeCombinedDiff(t *testing.T) {
	ctx := scm.WithCommitTime(context.Background(), time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	base := "function one\na\nb\nc\nd\ne\nf\ng\nh\ni\nj\nk\nl\n"
	filesystem, _, _ := gitMergeFixture(t, ctx,
		[]scm.Change{{Path: "f", Data: []byte(strings.Replace(base, "k\n", "K-main\n", 1))}, {Path: "nl", Data: []byte("x\nz\n")}},
		[]scm.Change{{Path: "f", Data: []byte(strings.Replace(base, "b\n", "B-feature\n", 1))}, {Path: "nl", Data: []byte("x\ny")}},
		[]scm.Change{
			{Path: "f", Data: []byte(strings.Replace(strings.Replace(base, "b\n", "B-both\n", 1), "k\n", "K-main\n", 1))},
			{Path: "nl", Data: []byte("x\nw")},
			{Path: "added", Data: []byte("new\n")},
			{Path: "file.txt", Delete: true},
		})
	// Git 2.47.3 and 2.54.0 print these patches, with index lines.
	want := `diff --cc added
index 0000000,0000000..3e75765
new file mode 100644
--- /dev/null
+++ b/added
@@@ -1,0 -1,0 +1,1 @@@
++new
diff --cc f
index 7142834,8f673ff..08b9530
--- a/f
+++ b/f
@@@ -1,6 -1,6 +1,6 @@@
  function one
  a
- b
 -B-feature
++B-both
  c
  d
  e
diff --cc file.txt
index df967b9,df967b9..0000000
deleted file mode 100644,100644
--- a/file.txt
+++ /dev/null
@@@ -1,1 -1,1 +1,0 @@@
--base
diff --cc nl
index 206b378,1b32298..9e693d8
--- a/nl
+++ b/nl
@@@ -1,2 -1,2 +1,2 @@@
  x
- z
 -y
++w
`
	show := gitRun(t, ctx, filesystem, "show")
	if _, patch, ok := strings.Cut(show, "    Merge feature\n\n"); !ok || patch != want {
		t.Errorf("show = %q, want patches %q", show, want)
	}
}

func TestGitCoalesceLost(t *testing.T) {
	lost := func(texts string, parents uint64) []gitLostLine {
		var out []gitLostLine
		for text := range strings.SplitSeq(texts, ",") {
			out = append(out, gitLostLine{text, parents})
		}
		return out
	}
	got := gitCoalesceLost(lost("a,b,c", 1), lost("b,d", 2), 2)
	want := []gitLostLine{{"a", 1}, {"b", 3}, {"c", 1}, {"d", 2}}
	if !slices.Equal(got, want) {
		t.Errorf("coalesced = %v, want %v", got, want)
	}
	// A line the new parent lost before the shared one keeps its place.
	got = gitCoalesceLost(lost("x,y", 1), lost("w,y", 2), 2)
	want = []gitLostLine{{"x", 1}, {"w", 2}, {"y", 3}}
	if !slices.Equal(got, want) {
		t.Errorf("coalesced = %v, want %v", got, want)
	}
	// The unbounded table here would have 2^32 cells. Even on 32-bit
	// builds the fallback must list the two inputs separately.
	many := make([]gitLostLine, 1<<16-1)
	if got := gitCoalesceLost(many, many, 2); len(got) != 2*len(many) {
		t.Fatalf("large merge: got %d lines", len(got))
	}
}
