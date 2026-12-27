package shell

import (
	"bytes"
	"context"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

func TestGitDiffInvalidAttribute(t *testing.T) {
	ws, _, _ := gitFixture(t)
	const attrs = "# comment\n[attr]doc -diff\n*.txt doc # comment\n*.txt -diff --bad\n[attr]doc$ -diff\n"
	if err := ws.WriteFile(t.Context(), ".gitattributes", []byte(attrs)); err != nil {
		t.Fatal(err)
	}
	status, out, diag := runScript(t, ws, "echo changed >>file.txt; git diff")
	const want = "# is not a valid attribute name: .gitattributes:3\n" +
		"-bad is not a valid attribute name: .gitattributes:4\n" +
		"doc$ is not a valid attribute name: .gitattributes:5\n"
	if status != 0 || !strings.Contains(out, "+changed\n") || diag != want {
		t.Fatalf("status %d, stdout %q, stderr %q", status, out, diag)
	}
}

func TestGitDiffLineLimit(t *testing.T) {
	ws, _, _ := gitFixture(t)
	ctx := t.Context()
	if err := ws.WriteFile(ctx, "file.txt", bytes.Repeat([]byte{'\n'}, maxDiffLines+1)); err != nil {
		t.Fatal(err)
	}
	checkLimit := func(script string) {
		t.Helper()
		status, out, diag := runScript(t, ws, script)
		if status == 0 || strings.Contains(out, "diff --git") || !strings.Contains(diag, "file.txt") ||
			!strings.Contains(diag, "1048576 lines") || !strings.Contains(diag, "git diff --name-only") {
			t.Fatalf("%s: status %d stdout %.120q stderr %q", script, status, out, diag)
		}
	}
	checkLimit("git diff")
	if status, out, diag := runScript(t, ws, "git diff --quiet"); status != 1 || out != "" || diag != "" {
		t.Fatalf("quiet: status %d stdout %.120q stderr %q", status, out, diag)
	}
	gitRun(t, ctx, ws, "add", "file.txt")
	checkLimit("git diff --cached")
	if got := gitRun(t, ctx, ws, "diff", "--cached", "--name-only"); got != "file.txt\n" {
		t.Fatalf("name-only: %.120q", got)
	}
	gitRun(t, ctx, ws, "commit", "-m", "many lines")
	checkLimit("git show HEAD")
	if err := ws.WriteFile(ctx, "file.txt", []byte("short\n")); err != nil {
		t.Fatal(err)
	}
	checkLimit("git diff")
	if err := ws.WriteFile(ctx, ".gitattributes", []byte("file.txt -diff\n")); err != nil {
		t.Fatal(err)
	}
	if got := gitRun(t, ctx, ws, "diff"); !strings.Contains(got, "Binary files") {
		t.Fatalf("binary: %.120q", got)
	}
}

func TestGitDiffLineLimitBeforeTypeAndMergeHeaders(t *testing.T) {
	large := gitFile{data: bytes.Repeat([]byte{'\n'}, maxDiffLines+1), mode: 0644, found: true}
	small := gitFile{data: []byte("short\n"), mode: 0644, found: true}
	link := gitFile{data: []byte("link"), mode: fs.ModeSymlink | 0777, found: true}
	var out bytes.Buffer
	if err := gitPatchDelta(t.Context(), &out, gitDelta{path: "file", old: link, new: large}, gitAutoDiff, gitAutoDiff, 3); err == nil || out.Len() != 0 {
		t.Fatalf("type change: error %v stdout %.120q", err, &out)
	}
	full, half := large, large
	full.data = large.data[:maxDiffLines]
	half.data = large.data[:maxDiffLines/2]
	for _, p := range []gitCombinedPath{
		{path: "file", result: large, parents: []gitFile{small, small}},
		{path: "file", result: small, parents: []gitFile{small, large}},
		{path: "file", result: full, parents: []gitFile{half, half, half}},
	} {
		if err := gitCombinedPatch(t.Context(), &out, p); err == nil || out.Len() != 0 {
			t.Fatalf("merge: error %v stdout %.120q", err, &out)
		}
	}
	binary := gitCombinedPath{path: "file", result: large, parents: []gitFile{small, small}, diffMode: gitBinaryDiff}
	if err := gitCombinedPatch(t.Context(), &out, binary); err != nil || !strings.Contains(out.String(), "Binary files differ") {
		t.Fatalf("binary merge: error %v stdout %.120q", err, &out)
	}
}

type gitDiffReads struct {
	scm.Provider
	files []string
}

func (p *gitDiffReads) ReadFile(ctx context.Context, repo, commit, name string) ([]byte, error) {
	p.files = append(p.files, name)
	return p.Provider.ReadFile(ctx, repo, commit, name)
}

func TestGitDiffReadsOnlyNeededFiles(t *testing.T) {
	ws, provider, first := gitFixture(t)
	mount := ws.State.Mounts["/project"]
	id, err := provider.Publish(t.Context(), "project", "main", first,
		[]scm.Change{{Path: ".gitattributes", Data: []byte("file.txt -diff\n")}}, "add attributes")
	if err != nil {
		t.Fatal(err)
	}
	mount.Commit = id
	ws.State.Mounts["/project"] = mount
	source := &gitDiffReads{Provider: provider}
	ws, err = vfs.Open(ws.State, map[string]scm.Provider{"memory": source})
	if err != nil {
		t.Fatal(err)
	}
	check := func(script string, wantStatus int, want string, reads ...string) {
		t.Helper()
		source.files = nil
		status, out, diag := runScript(t, ws, script)
		if status != wantStatus || out != want || diag != "" || !slices.Equal(source.files, reads) {
			t.Errorf("%s: status %d stdout %q stderr %q reads %q; want status %d stdout %q reads %q",
				script, status, out, diag, source.files, wantStatus, want, reads)
		}
	}
	check("echo untracked >new; git diff --quiet", 0, "")
	check("echo one >file.txt; echo two >dir/file.txt; git diff --quiet", 1, "", "dir/file.txt")
	check("git diff --quiet --diff-filter=M", 1, "", "dir/file.txt")
	check("git diff --exit-code --diff-filter=D", 0, "", "dir/file.txt", "file.txt")
	check("git diff --cached --name-only", 0, "")
	check("git diff --name-status", 0, "M\tdir/file.txt\nM\tfile.txt\n", "dir/file.txt", "file.txt")
	check("git diff --quiet -- missing", 0, "")
	check("git diff --name-only -- file.txt", 0, "file.txt\n", "file.txt")
	check("git diff --name-status -- 'dir/*.txt'", 0, "M\tdir/file.txt\n", "dir/file.txt")
	check("git diff --name-only -- dir/ file.txt/", 0, "dir/file.txt\n", "dir/file.txt")
	check("git diff --name-only -- file.txt file.txt/ 'dir/*.txt'", 0, "dir/file.txt\nfile.txt\n", "dir/file.txt", "file.txt")
	check("git diff --name-only -- file.txt/ file.txt", 0, "file.txt\n", "file.txt")
	gitRun(t, t.Context(), ws, "add", "-A")
	check("git diff --quiet", 0, "")
	check("git diff --cached --quiet", 1, "", "dir/file.txt")
	check("git diff --cached --name-only", 0, "dir/file.txt\nfile.txt\nnew\n", "dir/file.txt", "file.txt")
	check("git diff --cached --name-status -- file.txt new", 0, "M\tfile.txt\nA\tnew\n", "file.txt")
	check("git diff --cached --diff-filter=m --name-status --exit-code", 1, "A\tnew\n", "dir/file.txt", "file.txt")
	check("git diff --staged --quiet -- file.txt", 1, "", "file.txt")
	check("echo three >file.txt; git diff --name-only --exit-code", 1, "file.txt\n")
	check("git diff --quiet --name-status", 1, "")
}

func TestGitDiffFilterFormatsOnlyModifiedGoFiles(t *testing.T) {
	ws, _, _ := gitFixture(t)
	const script = `
echo 'package main' > 'two words.go'
echo 'package main' > removed.go
git add -A
echo 'package   main' > 'two words.go'
echo 'package   main' > untracked.go
rm removed.go
git diff --name-only -z --diff-filter=M -- '*.go' | xargs -0 -r gofmt -w -- || exit 2
cat 'two words.go' untracked.go
`
	status, out, diag := runScript(t, ws, script)
	if status != 0 || out != "package main\npackage   main\n" || diag != "" {
		t.Fatalf("got status %d stdout %q stderr %q", status, out, diag)
	}
}

func TestGitDiffUnsupportedForms(t *testing.T) {
	ws, _, _ := gitFixture(t)
	if err := ws.WriteFile(t.Context(), "file.txt", []byte("updated\n")); err != nil {
		t.Fatal(err)
	}
	for _, script := range []string{
		"git diff -U-1", "git diff -Ubad", "git diff -U 1", "git diff --unified=x",
		"git diff --diff-filter", "git diff --diff-filter=MZ",
		"git diff -- ../outside", "git diff -- file.txt /outside", "git diff -- ''",
		"git diff -- ':(exclude)file.txt'", "git diff file.txt",
	} {
		status, out, diag := runScript(t, ws, script)
		if status == 0 || out != "" || diag == "" {
			t.Errorf("%s: got status %d stdout %q stderr %q", script, status, out, diag)
		}
	}
}
