package shell

import (
	"context"
	"slices"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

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
	check("git diff --cached --name-only", 0, "")
	check("git diff --name-status", 0, "M\tdir/file.txt\nM\tfile.txt\n", "dir/file.txt", "file.txt")
	gitRun(t, t.Context(), ws, "add", "-A")
	check("git diff --quiet", 0, "")
	check("git diff --cached --quiet", 1, "", "dir/file.txt")
	check("git diff --cached --name-only", 0, "dir/file.txt\nfile.txt\nnew\n", "dir/file.txt", "file.txt")
	check("echo three >file.txt; git diff --name-only --exit-code", 1, "file.txt\n")
	check("git diff --quiet --name-status", 1, "")
}
