package shell

import (
	"bytes"
	"context"
	"io/fs"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

// Ignore files apply to the paths rg finds while walking, never to a path
// named on the command line. Expected results were taken from ripgrep.
func TestRipgrepIgnoreFiles(t *testing.T) {
	ctx := context.Background()
	provider := scm.NewMemory()
	pinned, err := provider.Seed("repo", "main", map[string][]byte{
		".gitignore":      []byte("example.txt\n"),
		"dir/example.txt": []byte("needle repo\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	state := vfs.NewState()
	state.Mounts["/repo"] = vfs.Mount{Provider: "memory", Repository: "repo", Commit: pinned}
	workspace, err := vfs.Open(state, map[string]scm.Provider{"memory": provider})
	if err != nil {
		t.Fatal(err)
	}
	engine := New()
	run := func(script string, wantStatus int, wantOutput string, ignoreFile string) {
		t.Helper()
		var out, stderr bytes.Buffer
		status, err := engine.Run(ctx, workspace, script, &out, &stderr)
		if err != nil || status != wantStatus || out.String() != wantOutput {
			t.Fatalf("Run(%q): status %d, output %q, stderr %q, error %v", script, status, out.String(), stderr.String(), err)
		}
		if ignoreFile == "" {
			if stderr.Len() != 0 {
				t.Errorf("Run(%q): unexpected stderr %q", script, stderr.String())
			}
		} else if diagnostic := stderr.String(); !strings.Contains(diagnostic, ignoreFile) {
			t.Errorf("Run(%q): expected a diagnostic naming %q, got %q", script, ignoreFile, diagnostic)
		}
	}
	run("mkdir -p /scratch/a /scratch/z /scratch/.hidden; echo needle > /scratch/a/visible; echo needle > /scratch/z/excluded; echo needle > /scratch/.hidden/example", 0, "", "")
	run("echo excluded > /scratch/z/.ignore; echo example > /scratch/.hidden/.ignore; echo ignored > /scratch/.gitignore; > /scratch/a/.rgignore", 0, "", "")
	run("rg needle /scratch/a", 0, "/scratch/a/visible:needle\n", "")
	run("rg needle /scratch/a/visible /scratch", 0, "/scratch/a/visible:needle\n/scratch/a/visible:needle\n", "")
	run("rg needle /scratch/z /scratch/a", 0, "/scratch/a/visible:needle\n", "")
	run("rg -q needle /scratch/z", 1, "", "")
	run("rg -q needle /scratch", 0, "", "")
	run("rg needle /scratch/z/excluded", 0, "needle\n", "")
	run("rg --no-ignore needle /scratch", 0, "/scratch/a/visible:needle\n/scratch/z/excluded:needle\n", "")
	run("rg --hidden needle /scratch/.hidden", 1, "", "")
	run("mkdir /scratch/.git; rg needle /scratch/a", 0, "/scratch/a/visible:needle\n", "")
	run("rm -r /scratch/.git", 0, "", "")
	run("echo a > /scratch/.rgignore; rg needle /scratch/a", 0, "/scratch/a/visible:needle\n", "")
	run("rg needle /scratch; echo $?", 0, "1\n", "")
	run("rg needle /repo/dir", 1, "", "")
	run("rg --no-ignore-parent needle /repo/dir", 0, "/repo/dir/example.txt:needle repo\n", "")
	run("rg --no-ignore needle /repo/dir", 0, "/repo/dir/example.txt:needle repo\n", "")
	run("rm /repo/.gitignore; rg needle /repo/dir", 0, "/repo/dir/example.txt:needle repo\n", "")
	if err := workspace.WriteLink(ctx, "/repo/dir/.ignore", []byte("example.txt"), fs.ModeSymlink|0777); err != nil {
		t.Fatal(err)
	}
	run("rg needle /repo/dir", 0, "/repo/dir/example.txt:needle repo\n", "")
	run("rg --no-ignore needle /repo/dir", 0, "/repo/dir/example.txt:needle repo\n", "")

	run("mkdir -p /priority/.git /priority/sub; echo needle > /priority/sub/keep.log", 0, "", "")
	run("echo '*.log' > /priority/.ignore; echo '!keep.log' > /priority/sub/.gitignore", 0, "", "")
	run("rg needle /priority", 1, "", "")
	run("echo '*.log' > /priority/.rgignore; echo '!keep.log' > /priority/sub/.ignore", 0, "", "")
	run("rg needle /priority", 1, "", "")
	run("echo '!keep.log' > /priority/sub/.rgignore; rg needle /priority", 0, "/priority/sub/keep.log:needle\n", "")

	// A worktree marker applies to descendant ignore files even when the
	// marker's own directory has no rules. Near matches are ordinary files.
	writeTestTree(t, workspace, map[string]string{
		"/tree/.git":                "gitdir: elsewhere\n",
		"/tree/sub/.gitignore":      "src/skip.go\n",
		"/tree/sub/patterns":        "src/keep.go\n",
		"/tree/sub/src/.hidden.go":  "needle\n",
		"/tree/sub/src/.ignore.bak": "*\n",
		"/tree/sub/src/.rgignore~":  "*\n",
		"/tree/sub/src/keep.go":     "needle\n",
		"/tree/sub/src/skip.go":     "needle\n",
	})
	run("cd /tree/sub; rg --files src", 0, "src/keep.go\n", "")
	run("rg --files --no-ignore-parent src", 0, "src/keep.go\nsrc/skip.go\n", "")
	run("rg --files --no-ignore-parent -t go src", 0, "src/.hidden.go\nsrc/keep.go\nsrc/skip.go\n", "")
	run("rg --files --no-ignore-parent -g 'src/skip.go' src", 0, "src/skip.go\n", "")
	run("rg --files --no-ignore --ignore-file patterns src", 0, "src/skip.go\n", "")

	// The worktree marker is two levels above src. Removing it disables
	// local .gitignore rules, but the parent is still checked for errors.
	run("echo keep.go >src/.gitignore; rg --files --no-ignore-parent src", 0, "src/skip.go\n", "")
	run("rm /tree/.git; rg --files --no-ignore-parent src", 0, "src/keep.go\nsrc/skip.go\n", "")
	run("rg --files --no-ignore-parent --no-require-git src", 0, "src/skip.go\n", "")
	run("echo '{broken' >>.gitignore; rg --files --no-ignore-parent src", 2, "src/keep.go\nsrc/skip.go\n", "/tree/sub/.gitignore: line 2")

	// Inspect the resolved ancestors without changing the output spelling.
	// Unreadable or dangling parent ignore files must not abort the walk.
	run("mkdir -p /tree/.git/info; >.gitignore", 0, "", "")
	if err := workspace.WriteFileMode(ctx, "/tree/.git/info/exclude", []byte("{broken\n"), 0200); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"/alias": "tree", "/tree/.ignore": "missing", "/tree/.rgignore": ".rgignore"} {
		if err := workspace.WriteLink(ctx, name, []byte(target), fs.ModeSymlink|0777); err != nil {
			t.Fatal(err)
		}
	}
	run("rg --files --no-ignore-parent /alias/sub/src", 0, "/alias/sub/src/skip.go\n", "")
	run("rg --files /alias/sub/src", 0, "/alias/sub/src/skip.go\n", "")

	run("mkdir /ignored; cd /ignored; echo needle > file; echo '*' > .ignore; rg needle", 2, "", "No files were searched")
	run("rg -q needle", 2, "", "No files were searched")
	run("rg needle .", 1, "", "")
	run("rg needle file", 0, "needle\n", "")
}

func TestRipgrepDirectoryLinkIgnores(t *testing.T) {
	ctx := context.Background()
	workspace, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	writeTestTree(t, workspace, map[string]string{
		"/p/src/.git/info/exclude": "pkg/exclude\n",
		"/p/src/.gitignore":        "pkg/git\n",
		"/p/src/.ignore":           "pkg/drop\npkg/inner/nested\npkg/kept\n",
		"/p/src/.rgignore":         "!pkg/kept\n",
		"/p/src/pkg/.gitignore":    "local\n",
		"/p/src/pkg/exclude":       "hit\n",
		"/p/src/pkg/git":           "hit\n",
		"/p/src/pkg/drop":          "hit\n",
		"/p/src/pkg/kept":          "hit\n",
		"/p/src/pkg/local":         "hit\n",
		"/p/src/pkg/inner/drop":    "hit\n",
		"/p/src/pkg/inner/nested":  "hit\n",
		"/p/other/.ignore":         "alias/kept\n",
		"/p/extra":                 "other/alias/inner/drop\nother/alias/kept\n",
	})
	if err := workspace.WriteLink(ctx, "/p/other/alias", []byte("../src/pkg"), fs.ModeSymlink|0777); err != nil {
		t.Fatal(err)
	}
	if err := workspace.Chdir(ctx, "/p"); err != nil {
		t.Fatal(err)
	}
	// The parent's pkg/drop does not match pkg/inner/drop (ripgrep 15).
	// A link followed during traversal keeps the walk's own ancestry.
	for _, test := range []struct{ args, want string }{
		{"other/alias", "other/alias/inner/drop\nother/alias/kept\n"},
		{"./other/alias/inner", "./other/alias/inner/drop\n"},
		{"src/pkg", "src/pkg/inner/drop\nsrc/pkg/kept\n"},
		{"--ignore-file extra other/alias", "other/alias/kept\n"},
		{"-g 'other/alias/drop' other/alias", "other/alias/drop\n"},
		{"other/alias/drop", "other/alias/drop\n"},
		{"--no-ignore-parent other/alias", "other/alias/drop\nother/alias/exclude\nother/alias/git\nother/alias/inner/drop\nother/alias/inner/nested\nother/alias/kept\n"},
		{"-L other", "other/alias/drop\nother/alias/exclude\nother/alias/git\nother/alias/inner/drop\nother/alias/inner/nested\nother/alias/local\n"},
	} {
		got, stderr, status := runShellScript(t, workspace, "rg --files --sort path "+test.args)
		if got != test.want || stderr != "" || status != 0 {
			t.Errorf("%s: status %d, stdout %q, stderr %q, want %q", test.args, status, got, stderr, test.want)
		}
	}
}

func TestRipgrepRootIgnoreDiagnostics(t *testing.T) {
	workspace := syntaxWorkspace(t)
	writeTestTree(t, workspace, map[string]string{"/.ignore": "{broken\n"})
	// The first diagnostic comes from the walk itself. The second is a
	// parent error because / was not an ancestor of the first operand.
	_, stderr, status := runShellScript(t, workspace, "rg --files --sort path / /w/dir")
	if status != 2 || strings.Count(stderr, "/.ignore: line 1") != 2 {
		t.Errorf("status %d, stderr %q", status, stderr)
	}
}

func TestRipgrepLinkedGitMarkerErrors(t *testing.T) {
	ctx := t.Context()
	memory := scm.NewMemory()
	pin, err := memory.Seed("repo", "main", map[string][]byte{
		"src/pkg/keep": []byte("hit\n"), "alt/pkg/keep": []byte("hit\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	pin, err = memory.Publish(ctx, "repo", "main", pin, []scm.Change{
		{Path: "broken", Mode: fs.ModeSymlink | 0777, Data: []byte("metadata")},
	}, "Add linked Git marker")
	if err != nil {
		t.Fatal(err)
	}
	state := vfs.NewState()
	state.Mounts["/repo"] = vfs.Mount{Provider: "test", Repository: "repo", Commit: pin}
	workspace, err := vfs.Open(state, map[string]scm.Provider{"test": failedRead{memory, fs.ErrPermission}})
	if err != nil {
		t.Fatal(err)
	}
	writeTestTree(t, workspace, map[string]string{"/outside/info/exclude": "keep\n"})
	for name, target := range map[string]string{
		"/repo/alias": "src/pkg", "/repo/src/.git": "../broken",
		"/repo/other": "alt/pkg", "/repo/alt/.git": "/outside",
	} {
		if err := workspace.WriteLink(ctx, name, []byte(target), fs.ModeSymlink|0777); err != nil {
			t.Fatal(err)
		}
	}
	// A local mount boundary prevents discovery through that marker.
	// A denied provider read must fail the search using the logical name.
	for _, test := range []struct{ args, want string }{
		{"/repo/other", "/repo/other/keep\n"},
		{"--no-ignore-vcs /repo/alias", "/repo/alias/keep\n"},
	} {
		got, stderr, status := runShellScript(t, workspace, "rg --files "+test.args)
		if status != 0 || got != test.want || stderr != "" {
			t.Errorf("%s: status %d, stdout %q, stderr %q", test.args, status, got, stderr)
		}
	}
	got, stderr, status := runShellScript(t, workspace, "rg --files /repo/alias")
	if status != 2 || got != "" || !strings.Contains(stderr, "/repo/alias") || !strings.Contains(stderr, "Permission denied") {
		t.Errorf("denied marker: status %d, stdout %q, stderr %q", status, got, stderr)
	}
}

func TestRipgrepInaccessibleIgnoreFiles(t *testing.T) {
	ctx := t.Context()
	workspace := syntaxWorkspace(t)
	writeTestTree(t, workspace, map[string]string{"real/sub/drop": "hit\n", "real/sub/keep": "hit\n"})
	if err := workspace.Mkdir(ctx, "meta/info", true); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{
		"alias": "real", "real/.git": "../meta", "real/.ignore": "missing", "real/.rgignore": ".rgignore",
	} {
		if err := workspace.WriteLink(ctx, name, []byte(target), fs.ModeSymlink|0777); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"real/.gitignore", "meta/info/exclude"} {
		if err := workspace.WriteFileMode(ctx, name, []byte("drop\n"), 0200); err != nil {
			t.Fatal(err)
		}
	}
	for _, root := range []string{"alias", "real", "alias/sub"} {
		got, stderr, status := runShellScript(t, workspace, "rg --files --sort path "+root)
		prefix := strings.TrimSuffix(root, "/sub")
		if status != 0 || stderr != "" || got != prefix+"/sub/drop\n"+prefix+"/sub/keep\n" {
			t.Errorf("%s: status %d, stdout %q, stderr %q", root, status, got, stderr)
		}
	}
	// Explicit --ignore-file errors are still reported.
	got, stderr, status := runShellScript(t, workspace, "rg --files --ignore-file real/.gitignore alias")
	if status != 2 || got != "" || !strings.Contains(stderr, "real/.gitignore") || !strings.Contains(stderr, "Permission denied") {
		t.Errorf("explicit file: status %d, stdout %q, stderr %q", status, got, stderr)
	}
}

// The provider lists the exclusion file but cannot return its contents.
type ripgrepMissingExclude struct{ scm.Provider }

func (p ripgrepMissingExclude) ReadFile(ctx context.Context, repo, commit, name string) ([]byte, error) {
	if name == "meta/info/exclude" {
		return nil, fs.ErrNotExist
	}
	return p.Provider.ReadFile(ctx, repo, commit, name)
}

func TestRipgrepProviderMissingExclude(t *testing.T) {
	memory := scm.NewMemory()
	pin, err := memory.SeedFiles("repo", "main", []scm.Change{
		{Path: "meta/info/exclude", Data: []byte("drop\n")}, {Path: "real/sub/drop"},
		{Path: "real/.git", Mode: fs.ModeSymlink | 0777, Data: []byte("../meta")},
		{Path: "alias", Mode: fs.ModeSymlink | 0777, Data: []byte("real")},
	})
	if err != nil {
		t.Fatal(err)
	}
	state := vfs.NewState()
	state.Cwd = "/repo"
	state.Mounts["/repo"] = vfs.Mount{Provider: "test", Repository: "repo", Commit: pin}
	workspace, err := vfs.Open(state, map[string]scm.Provider{"test": ripgrepMissingExclude{memory}})
	if err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{"alias", "real", "alias/sub"} {
		var out, stderr bytes.Buffer
		var reported error
		ctx := vfs.WithReadErrorHandler(t.Context(), func(err error) { reported = err })
		status, err := New().Run(ctx, workspace, "rg --files "+root, &out, &stderr)
		if err != nil || reported != fs.ErrNotExist || status != 2 || out.Len() != 0 || !strings.Contains(stderr.String(), "rg: "+root+":") {
			t.Errorf("%s: status %d, stdout %q, stderr %q, host %v, error %v", root, status, &out, &stderr, reported, err)
		}
	}
}

type ripgrepDirectoryCounter struct {
	scm.Provider
	reads map[string]int
}

func (p *ripgrepDirectoryCounter) ReadDir(ctx context.Context, repo, commit, dir string) ([]scm.Entry, error) {
	p.reads[dir]++
	return p.Provider.ReadDir(ctx, repo, commit, dir)
}

func TestRipgrepChecksIgnoreFilesInOneWalk(t *testing.T) {
	ctx := context.Background()
	memory := scm.NewMemory()
	pinned, err := memory.Seed("repo", "main", map[string][]byte{"sub/.hidden": []byte("needle\n")})
	if err != nil {
		t.Fatal(err)
	}
	provider := &ripgrepDirectoryCounter{Provider: memory, reads: make(map[string]int)}
	state := vfs.NewState()
	state.Mounts["/repo"] = vfs.Mount{Provider: "test", Repository: "repo", Commit: pinned}
	workspace, err := vfs.Open(state, map[string]scm.Provider{"test": provider})
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	status, err := New().Run(ctx, workspace, "rg needle /repo", &stdout, &stderr)
	if err != nil || status != 1 || stdout.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("status %d, stdout %q, stderr %q, error %v", status, stdout.String(), stderr.String(), err)
	}
	if reads := provider.reads["sub"]; reads != 1 {
		t.Errorf("sub was listed %d times, want 1", reads)
	}
}

// A UTF-8 byte order mark at the start of an ignore file is not part of the
// first pattern. Git skips one and ripgrep 15 skips any number; a mark at
// the start of a later line stays part of that pattern. Expected results
// were taken from Git 2.47 and 2.54 and ripgrep 15.2 (ripgrep 14 keeps the
// mark).
func TestIgnoreFileByteOrderMark(t *testing.T) {
	ctx := context.Background()
	filesystem, _, _ := gitFixture(t)
	if err := filesystem.Mkdir(ctx, "/project/sub", false); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		".gitignore": "\ufeffa.txt\n", "sub/.gitignore": "\ufeff\ufeffb.txt\nc.txt\n\ufeffd.txt\n",
		"a.txt": "needle\n", "b.txt": "needle\n", "sub/b.txt": "needle\n", "sub/c.txt": "needle\n", "sub/d.txt": "needle\n",
	} {
		if err := filesystem.WriteFile(ctx, "/project/"+name, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	want := "?? .gitignore\n?? b.txt\n?? sub/\n"
	if got := gitRun(t, ctx, filesystem, "status", "--short"); got != want {
		t.Errorf("status = %q, want %q", got, want)
	}
	gitRun(t, ctx, filesystem, "add", "-A")
	want = "A  .gitignore\nA  b.txt\nA  sub/.gitignore\nA  sub/b.txt\nA  sub/d.txt\n"
	if got := gitRun(t, ctx, filesystem, "status", "--short"); got != want {
		t.Errorf("after add -A = %q, want %q", got, want)
	}

	engine := New()
	for _, test := range []struct{ script, want string }{
		{"rg -l needle | sort", "b.txt\nsub/d.txt\n"},
		{`printf '\357\273\277\357\273\277b.txt\n' > .ignore; rg -l needle`, "sub/d.txt\n"},
		{`printf 'x\n\357\273\277b.txt\n' > .ignore; rg -l needle | sort`, "b.txt\nsub/d.txt\n"},
	} {
		var out, stderr bytes.Buffer
		status, err := engine.Run(ctx, filesystem, test.script, &out, &stderr)
		if err != nil || status != 0 || out.String() != test.want {
			t.Errorf("Run(%q): status %d, output %q, want %q, stderr %q, error %v", test.script, status, out.String(), test.want, stderr.String(), err)
		}
	}
}

func TestRipgrepIgnoreFlagOrder(t *testing.T) {
	workspace, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	writeTestTree(t, workspace, map[string]string{
		"/.ignore":               "parent\n",
		"/rules":                 "extra\n",
		"/src/.ignore":           "dot\n",
		"/src/.gitignore":        "vcs\n",
		"/src/.git/info/exclude": "exclude\n",
		"/plain/.gitignore":      "vcs\n",

		"/src/.hidden": "hit\n", "/src/keep": "hit\n", "/src/parent": "hit\n",
		"/src/dot": "hit\n", "/src/vcs": "hit\n", "/src/exclude": "hit\n", "/src/extra": "hit\n",
		"/plain/vcs": "hit\n", "/plain/keep": "hit\n",
	})
	for _, tc := range []struct{ args, want string }{
		{"--no-ignore-parent --ignore hit src", "src/keep\n"},
		{"--ignore --no-ignore-parent hit src", "src/keep\nsrc/parent\n"},
		{"--no-ignore-dot --no-ignore-vcs --no-ignore-exclude --ignore hit src", "src/keep\n"},
		{"--no-ignore --ignore-dot hit src", "src/exclude\nsrc/keep\nsrc/parent\nsrc/vcs\n"},
		{"--no-ignore --ignore-vcs hit src", "src/dot\nsrc/exclude\nsrc/keep\nsrc/parent\n"},
		{"--no-ignore --ignore-vcs --ignore-exclude hit src", "src/dot\nsrc/keep\nsrc/parent\n"},
		{"--no-ignore --ignore-dot --ignore-parent hit src", "src/exclude\nsrc/keep\nsrc/vcs\n"},
		{"--no-ignore-files --ignore hit src", "src/extra\nsrc/keep\n"},
		{"--no-require-git --ignore hit plain", "plain/keep\n"},
		{"-u --ignore -u hit src", "src/.hidden\nsrc/keep\n"},
		{"-uu --ignore --no-hidden -u hit src", "src/keep\n"},
	} {
		script := "rg -l --sort path --ignore-file rules " + tc.args
		out, stderr, status := runShellScript(t, workspace, script)
		if status != 0 || out != tc.want || stderr != "" {
			t.Errorf("Run(%q): status %d, stdout %q, stderr %q, want %q", script, status, out, stderr, tc.want)
		}
	}
}

func TestRipgrepGitignoreDiagnosticsOutsideRepository(t *testing.T) {
	workspace, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	writeTestTree(t, workspace, map[string]string{
		"/parent/.gitignore": "F\n{broken\n", "/parent/dir/F": "hit\n",
		"/local/.gitignore": "F\n{broken\n", "/local/F": "hit\n",
		"/unreadable/dir/F": "hit\n",
	})
	ctx := context.Background()
	if err := workspace.WriteFileMode(ctx, "/unreadable/.gitignore", []byte("{broken\n"), 0200); err != nil {
		t.Fatal(err)
	}
	if err := workspace.WriteLink(ctx, "/unreadable/dir/.gitignore", []byte("missing"), fs.ModeSymlink|0777); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args, want string
		status     int
		warn       bool
	}{
		{"--no-ignore-parent --ignore parent/dir", "parent/dir/F\n", 2, true},
		{"--no-ignore --ignore-vcs local", "local/F\n", 0, true},
		{"--no-ignore-parent --ignore unreadable/dir", "unreadable/dir/F\n", 0, false},
	} {
		out, stderr, status := runShellScript(t, workspace, "rg --files "+tc.args)
		if status != tc.status || out != tc.want || (stderr != "") != tc.warn {
			t.Errorf("%s: status %d, stdout %q, stderr %q, want %d, %q, warning %t", tc.args, status, out, stderr, tc.status, tc.want, tc.warn)
		}
	}
}

func TestRipgrepUnrestrictedLimit(t *testing.T) {
	workspace, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	const short = "rg: error parsing flag -u: flag can only be repeated up to 3 times\n"
	const long = "rg: error parsing flag --unrestricted: flag can only be repeated up to 3 times\n"
	for _, tc := range []struct{ args, want string }{
		{"-uuuuY", short},
		{"-uuuYuu", "rg: unrecognized flag -Y\n"},
		{"-uu --ignore --unrestricted --unrestricted", long},
		{"--unrestricted -uu -u=s", short},
		{"-uuu --unrestricted=s", long},
		{"--help -uuuu", short},
	} {
		out, stderr, status := runShellScript(t, workspace, "rg "+tc.args)
		if status != 2 || out != "" || stderr != tc.want {
			t.Errorf("%s: status %d, stdout %q, stderr %q, want %q", tc.args, status, out, stderr, tc.want)
		}
	}
}
