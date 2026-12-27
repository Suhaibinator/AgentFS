package shell

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

func TestSearchSeesEditsAcrossPipelineHandoff(t *testing.T) {
	// The first directory is listed while pages waits in Flush. Reading
	// stdin gives that stage a turn to add a file in the second directory.
	for _, command := range []string{"rg", "grep -r"} {
		t.Run(command, func(t *testing.T) {
			script := "mkdir first last; echo match >first/a; " +
				"{ pages 2; echo match >last/b; } | " + command + " match first - last"
			var out, diagnostic bytes.Buffer
			engine := pipeEngine(new(int))
			status, err := engine.Run(t.Context(), syntaxWorkspace(t), script, &out, &diagnostic)
			const want = "first/a:match\nlast/b:match\n"
			if err != nil || status != 0 || out.String() != want || diagnostic.Len() != 0 {
				t.Fatalf("status %d, error %v, stdout %q, stderr %q", status, err, out.String(), diagnostic.String())
			}
		})
	}
}

type searchHostOutput struct {
	data    bytes.Buffer
	onWrite func()
}

func (w *searchHostOutput) Write(data []byte) (int, error) {
	if w.onWrite != nil {
		w.onWrite()
		w.onWrite = nil
	}
	return w.data.Write(data)
}

func TestSearchSeesHostEdits(t *testing.T) {
	for _, command := range []string{"rg", "grep -r"} {
		for _, stream := range []string{"stdin", "stdout"} {
			t.Run(command+"/"+stream, func(t *testing.T) {
				workspace := syntaxWorkspace(t)
				engine := New()
				var out searchHostOutput
				var diagnostic bytes.Buffer
				// Replace one file with another between directory reads.
				// The overlay size stays the same.
				edit := func() {
					if err := workspace.Remove(t.Context(), "last/old", false); err != nil {
						t.Fatal(err)
					}
					if err := workspace.WriteFile(t.Context(), "last/b", []byte("match\n")); err != nil {
						t.Fatal(err)
					}
				}
				if stream == "stdin" {
					engine.Stdin = func(string, io.Writer) io.Reader {
						edit()
						return strings.NewReader("")
					}
				} else {
					out.onWrite = edit
				}
				script := "mkdir first last; echo match >first/a; echo old >last/old; " + command + " match first - last"
				status, err := engine.Run(t.Context(), workspace, script, &out, &diagnostic)
				const want = "first/a:match\nlast/b:match\n"
				if err != nil || status != 0 || out.data.String() != want || diagnostic.Len() != 0 {
					t.Fatalf("status %d, error %v, stdout %q, stderr %q", status, err, out.data.String(), diagnostic.String())
				}
			})
		}
	}
}

func TestSearchSeesFlushAfterOverlayReplacement(t *testing.T) {
	for _, command := range []string{"rg", "grep -r"} {
		for _, edit := range []string{"parent traversal", "atomic edit"} {
			t.Run(command+"/"+edit, func(t *testing.T) {
				ctx := t.Context()
				ws := syntaxWorkspace(t)
				if err := ws.Touch(ctx, "dir/a.txt", false); err != nil {
					t.Fatal(err)
				}
				// Both parent traversal and an atomic shell edit can replace the
				// overlay map without changing any path or modification time.
				out := searchHostOutput{onWrite: func() {
					if edit == "parent traversal" {
						if err := ws.Mkdir(ctx, "dir/..", true); err != nil {
							t.Fatal(err)
						}
					} else if status, _, diag := runScript(t, ws, "mkdir -p dir"); status != 0 {
						t.Fatalf("mkdir: status %d, stderr %q", status, diag)
					}
					if err := ws.FlushBufferedWrite(ctx, "dir/a.txt", []byte("alpha\n")); err != nil {
						t.Fatal(err)
					}
				}}
				var diag bytes.Buffer
				status, err := New().Run(ctx, ws, command+" alpha .", &out, &diag)
				if err != nil || status != 0 || out.data.String() != "./a.txt:alpha\n./dir/a.txt:alpha\n" || diag.Len() != 0 {
					t.Fatalf("status %d, error %v, stdout %q, stderr %q", status, err, out.data.String(), diag.String())
				}
			})
		}
	}
}

func TestSearchSeesBranchSwitchDuringOutput(t *testing.T) {
	ctx := t.Context()
	ws, provider, base := gitFixture(t)
	if _, err := provider.Publish(ctx, "project", "other", base, []scm.Change{
		{Path: "file.txt", Delete: true}, {Path: "dir/file.txt", Delete: true},
		{Path: "other.txt", Data: []byte("other\n")},
	}, "switch target"); err != nil {
		t.Fatal(err)
	}
	if err := ws.WriteFile(ctx, "file.txt", []byte("base\n")); err != nil {
		t.Fatal(err)
	}
	if err := ws.Chdir(ctx, "dir"); err != nil {
		t.Fatal(err)
	}
	// The switch replaces a redundant file entry with the now-empty cwd,
	// leaving both the overlay size and modification clock unchanged.
	out := searchHostOutput{onWrite: func() {
		if status, _, diag := runScript(t, ws, "git switch -q other"); status != 0 {
			t.Fatalf("git switch: status %d, stderr %q", status, diag)
		}
	}}
	var diag bytes.Buffer
	status, err := New().Run(ctx, ws, "rg --files . ..", &out, &diag)
	if err != nil || status != 0 || out.data.String() != "./file.txt\n../other.txt\n" || diag.Len() != 0 {
		t.Fatalf("status %d, error %v, stdout %q, stderr %q", status, err, out.data.String(), diag.String())
	}
}

func TestSearchSeesReplacementPendingCommit(t *testing.T) {
	ctx := t.Context()
	ws, _, _ := gitFixture(t)
	stage := func(data string) {
		t.Helper()
		if err := ws.WriteFile(ctx, "file.txt", []byte(data)); err != nil {
			t.Fatal(err)
		}
		gitRun(t, ctx, ws, "add", "file.txt")
	}
	stage("first")
	gitRun(t, ctx, ws, "commit", "-m", "first")
	stage("second")
	// Restore the working file to HEAD while retaining the staged change.
	delete(ws.State.Overlay, ws.Abs("file.txt"))
	indexed := ws.WithSearchIndex()
	check := func(want string) {
		t.Helper()
		if data, err := indexed.ReadFile(ctx, "file.txt"); err != nil || string(data) != want {
			t.Fatalf("read %q, %v, want %q", data, err, want)
		}
	}
	check("first")
	gitRun(t, ctx, ws, "push")
	gitRun(t, ctx, ws, "commit", "-m", "second")
	check("second")
}

type searchListingProvider struct {
	scm.Provider
	onRead func()
}

func (p *searchListingProvider) ReadDir(ctx context.Context, repo, commit, dir string) ([]scm.Entry, error) {
	if fn := p.onRead; fn != nil {
		p.onRead = nil
		fn()
	}
	return p.Provider.ReadDir(ctx, repo, commit, dir)
}

func TestSearchKeepsPendingChangesDuringPush(t *testing.T) {
	ctx := t.Context()
	original, memory, _ := gitFixture(t)
	provider := &searchListingProvider{Provider: memory}
	ws, err := vfs.Open(original.State, map[string]scm.Provider{"memory": provider})
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.WriteFile(ctx, "new", []byte("added")); err != nil {
		t.Fatal(err)
	}
	if err := ws.Remove(ctx, "file.txt", false); err != nil {
		t.Fatal(err)
	}
	gitRun(t, ctx, ws, "add", "-A")
	gitRun(t, ctx, ws, "commit", "-m", "replace file")
	view := ws.WithSearchIndex()
	check := func(want ...string) {
		t.Helper()
		entries, err := view.ReadDir(ctx, ".")
		var got []string
		for _, e := range entries {
			got = append(got, e.Name)
		}
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("listing = %v, %v, want %v", got, err, want)
		}
	}
	check("dir", "new")
	provider.onRead = func() {
		gitRun(t, ctx, ws, "push")
		// Refresh the index and add the first overlay entry while the
		// original listing is suspended.
		check("dir", "new")
		if err := ws.WriteFile(ctx, "after", []byte("after")); err != nil {
			t.Fatal(err)
		}
	}
	check("after", "dir", "new")
	check("after", "dir", "new")
}
