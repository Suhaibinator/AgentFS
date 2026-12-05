//go:build darwin || linux

package conformance

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/vfs"
)

type gitResult struct {
	output      string
	diagnostics string
	ok          bool
	code        int
}

type gitOracle struct {
	t                       *testing.T
	ctx                     context.Context
	bin, repository, remote string
	sandbox                 string
	env                     []string
	virtual                 *vfs.FS
	provider                *scm.Memory
	engine                  *shell.Engine
}

func newGitOracle(t *testing.T) *gitOracle {
	t.Helper()
	bin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("local Git is unavailable")
	}
	root := t.TempDir()
	home, hooks, template := filepath.Join(root, "home"), filepath.Join(root, "hooks"), filepath.Join(root, "template")
	tmp := filepath.Join(root, "tmp")
	for _, dir := range []string{home, hooks, template, tmp} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	t.Cleanup(cancel)
	stamp := "2026-01-02T03:04:05Z"
	created, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		t.Fatal(err)
	}
	g := &gitOracle{
		t: t, ctx: scm.WithCommitTime(ctx, created), bin: bin,
		sandbox: root, repository: filepath.Join(root, "work"), remote: filepath.Join(root, "bare"),
		provider: scm.NewMemory(), engine: shell.New(),
		env: []string{
			"HOME=" + home, "XDG_CONFIG_HOME=" + home, "TMPDIR=" + tmp, "PATH=" + filepath.Dir(bin) + ":/usr/bin:/bin",
			"LC_ALL=C", "TZ=UTC", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_SYSTEM=" + os.DevNull,
			"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=file",
			"GIT_TEMPLATE_DIR=" + template, "GIT_AUTHOR_DATE=" + stamp, "GIT_COMMITTER_DATE=" + stamp,
		},
	}
	config := []struct{ key, value string }{
		{"core.hooksPath", hooks},
		{"user.name", "Git Oracle"},
		{"user.email", "oracle@example.invalid"},
		{"commit.gpgSign", "false"},
		{"tag.gpgSign", "false"},
		{"maintenance.auto", "false"},
		{"gc.auto", "0"},
		{"credential.helper", ""},
		{"core.filemode", "true"},
		{"core.autocrlf", "false"},
		{"core.precomposeUnicode", "true"},
		{"color.ui", "never"},
		{"core.quotePath", "true"},
		{"init.defaultBranch", "main"},
		{"push.default", "simple"},
	}
	g.env = append(g.env, fmt.Sprintf("GIT_CONFIG_COUNT=%d", len(config)))
	for i, setting := range config {
		g.env = append(g.env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, setting.key), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, setting.value))
	}

	g.require(g.local(root, "init", g.repository))
	g.require(g.local(root, "init", "--bare", g.remote))
	files := map[string][]byte{"anchor": []byte("initial\n"), "group/item": []byte("old\n"), "tool": []byte("run\n")}
	for name, data := range files {
		p := filepath.Join(g.repository, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	g.require(g.local(g.repository, "add", "-A"))
	g.require(g.local(g.repository, "commit", "-m", "Initial commit"))
	g.require(g.local(g.repository, "remote", "add", "origin", g.remote))
	g.require(g.local(g.repository, "push", "-u", "origin", "main"))
	id, err := g.provider.Seed("repo", "main", files)
	if err != nil {
		t.Fatal(err)
	}
	state := vfs.NewState()
	state.Mounts["/repo"] = vfs.Mount{Provider: "memory", Repository: "repo", Commit: id, Branch: "main"}
	state.Cwd = "/repo"
	g.virtual, err = vfs.Open(state, map[string]scm.Provider{"memory": g.provider})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func (g *gitOracle) local(dir string, args ...string) gitResult {
	g.t.Helper()
	ctx, cancel := context.WithTimeout(g.ctx, 4*time.Second)
	defer cancel()
	cmd := oracleCommand(g.t, ctx, g.sandbox, g.bin, args...)
	cmd.Dir, cmd.Env = dir, g.env
	var output, diagnostics capture
	cmd.Stdout, cmd.Stderr = &output, &diagnostics
	boundOracleProcess(cmd)
	err := cmd.Run()
	if output.overflow || diagnostics.overflow {
		g.t.Fatalf("local Git %v exceeded output limits", args)
	}
	var exit *exec.ExitError
	if ctx.Err() != nil || (err != nil && (!errors.As(err, &exit) || exit.ExitCode() < 0)) {
		g.t.Fatalf("local Git %v: execution failed: %v (context: %v)", args, err, ctx.Err())
	}
	code := 0
	if err != nil {
		code = exit.ExitCode()
	}
	return gitResult{output.data.String(), diagnostics.data.String(), err == nil, code}
}

func gitShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func (g *gitOracle) command(args ...string) gitResult {
	g.t.Helper()
	words := []string{"git"}
	for _, arg := range args {
		words = append(words, gitShellQuote(arg))
	}
	var output, diagnostics capture
	code, err := g.engine.Run(g.ctx, g.virtual, strings.Join(words, " "), &output, &diagnostics)
	if output.overflow || diagnostics.overflow {
		g.t.Fatalf("virtual Git %v exceeded output limits", args)
	}
	if err != nil {
		g.t.Fatalf("virtual Git %v: %v", args, err)
	}
	if err := g.virtual.State.Validate(); err != nil {
		g.t.Fatalf("virtual Git %v corrupted state: %v", args, err)
	}
	return gitResult{output.data.String(), diagnostics.data.String(), code == 0, code}
}

func (g *gitOracle) require(r gitResult) string {
	g.t.Helper()
	if !r.ok {
		g.t.Fatalf("Git command failed: %s%s", r.output, r.diagnostics)
	}
	return r.output
}

func (g *gitOracle) compareExit(label string, args ...string) {
	g.t.Helper()
	local, virtual := g.local(g.repository, args...), g.command(args...)
	if local.ok != virtual.ok {
		g.t.Errorf("%s git %q success = %v, local = %v\nvirtual: %s%s\nlocal: %s%s", label, args, virtual.ok, local.ok, virtual.output, virtual.diagnostics, local.output, local.diagnostics)
	}
}

func (g *gitOracle) compare(label string, normalize func(string) string, args ...string) {
	g.t.Helper()
	local, virtual := g.local(g.repository, args...), g.command(args...)
	if local.ok != virtual.ok || (local.ok && normalize(local.output) != normalize(virtual.output)) {
		g.t.Errorf("%s git %q\nvirtual (success %v): %q %s\nlocal (success %v): %q %s", label, args, virtual.ok, virtual.output, virtual.diagnostics, local.ok, local.output, local.diagnostics)
	}
}

func gitExact(s string) string { return s }

func gitSortedLines(s string) string {
	lines := strings.Split(s, "\n")
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func gitSubjects(s string) string {
	var subjects []string
	for line := range strings.SplitSeq(strings.TrimSuffix(s, "\n"), "\n") {
		_, subject, _ := strings.Cut(line, " ")
		subjects = append(subjects, subject)
	}
	return strings.Join(subjects, "\n")
}

// Object hashes identify each implementation's objects. All other patch lines
// carry the patch. Hunk headings can also include a heuristic section label.
func gitPatchText(s string) string {
	var lines []string
	for line := range strings.SplitSeq(s, "\n") {
		if strings.HasPrefix(line, "index ") {
			continue
		}
		if strings.HasPrefix(line, "@@ ") {
			if header, _, ok := strings.Cut(line, " @@"); ok {
				line = header + " @@"
			}
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func (g *gitOracle) write(name, content string, mode fs.FileMode) {
	g.t.Helper()
	if err := os.WriteFile(filepath.Join(g.repository, name), []byte(content), mode); err != nil {
		g.t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(g.repository, name), mode); err != nil {
		g.t.Fatal(err)
	}
	if err := g.virtual.WriteFileMode(g.ctx, name, []byte(content), mode); err != nil {
		g.t.Fatal(err)
	}
}

func (g *gitOracle) remove(name string) {
	g.t.Helper()
	if err := os.Remove(filepath.Join(g.repository, name)); err != nil {
		g.t.Fatal(err)
	}
	if err := g.virtual.Remove(g.ctx, name, false); err != nil {
		g.t.Fatal(err)
	}
}

func (g *gitOracle) remoteBlob(name string) {
	g.t.Helper()
	local := g.local(g.remote, "show", "main:"+name)
	tip, err := g.provider.Resolve(g.ctx, "repo", "main")
	if err != nil {
		g.t.Fatal(err)
	}
	virtual, err := g.provider.ReadFile(g.ctx, "repo", tip, name)
	if (err == nil) != local.ok || (local.ok && local.output != string(virtual)) {
		g.t.Errorf("published %s: local Git = %q (success %v), virtual = %q (%v)", name, local.output, local.ok, virtual, err)
	}
}

func TestVirtualGitLocalSnapshots(t *testing.T) {
	g := newGitOracle(t)
	g.write("anchor", "stage me\n", 0o644)
	g.write("tool", "run\n", 0o755)
	g.write("with space", "new\n", 0o644)
	g.compareExit("partial stage", "add", "--", "anchor", "tool", "with space")
	g.write("anchor", "work tree\n", 0o644)
	g.write("group/item", "unstaged\n", 0o644)
	g.write("new", "untracked\n", 0o644)
	g.compare("staged and working changes", gitExact, "status", "--short")
	g.compare("staged content and executable change", gitPatchText, "diff", "--cached")
	g.compare("working changes exclude untracked content", gitPatchText, "diff")
	g.compareExit("commit index", "commit", "-m", "staged snapshot\n\nDetails")
	for _, name := range []string{"anchor", "tool", "with space", "group/item", "new"} {
		g.compare("local commit", gitExact, "show", "HEAD:"+name)
		g.remoteBlob(name)
	}
	g.compare("local history", gitSubjects, "log", "--oneline", "-n", "2")
	g.compare("unstaged changes survive commit", gitSortedLines, "status", "--short")
	g.compareExit("push staged snapshot", "push")
	for _, name := range []string{"anchor", "tool", "with space", "group/item", "new"} {
		g.remoteBlob(name)
	}
	localMode, _, _ := strings.Cut(g.require(g.local(g.remote, "ls-tree", "main", "--", "tool")), " ")
	tip, err := g.provider.Resolve(g.ctx, "repo", "main")
	if err != nil {
		t.Fatal(err)
	}
	entries, err := g.provider.ReadDir(g.ctx, "repo", tip, "")
	if err != nil {
		t.Fatal(err)
	}
	virtualExecutable := false
	for _, entry := range entries {
		if entry.Name == "tool" {
			virtualExecutable = entry.Mode&0o111 != 0
		}
	}
	if localMode != "100755" || !virtualExecutable {
		t.Errorf("publication lost executable mode: local Git %s, virtual executable %t", localMode, virtualExecutable)
	}

	g.compare("unstaged changes survive push", gitSortedLines, "status", "--short")
	g.compare("published history", gitSubjects, "log", "--oneline", "-n", "2")
}

func TestVirtualGitLocalIndexEdges(t *testing.T) {
	t.Run("staged-deletion-recreated", func(t *testing.T) {
		g := newGitOracle(t)
		g.remove("anchor")
		g.compareExit("stage removal", "add", "anchor")
		g.write("anchor", "recreated\n", 0o644)
		g.compare("recreated path is untracked", gitExact, "status", "--short")
		g.compare("working patch ignores untracked recreation", gitPatchText, "diff")
		g.compare("index retains removal", gitPatchText, "diff", "--cached")
		g.compareExit("commit deletion", "commit", "-m", "remove")
		g.compare("recreation survives commit", gitSortedLines, "status", "--short")
	})
	t.Run("cancel-staged-addition", func(t *testing.T) {
		g := newGitOracle(t)
		g.write("new", "new\n", 0o644)
		g.compareExit("stage new file", "add", "new")
		g.remove("new")
		g.compare("removal is unstaged", gitSortedLines, "status", "--short")
		g.compareExit("cancel addition", "add", "new")
		g.compareExit("missing path no longer matches", "add", "new")
		g.compare("nothing remains staged", gitPatchText, "diff", "--cached")
	})
	t.Run("unmatched-multipath-add", func(t *testing.T) {
		g := newGitOracle(t)
		g.write("anchor", "modified\n", 0o644)
		g.compareExit("mixed matching and missing paths", "add", "--", "anchor", "absent")
		g.compare("failed add leaves index untouched", gitPatchText, "diff", "--cached")
	})

	t.Run("path-quoting", func(t *testing.T) {
		g := newGitOracle(t)
		for _, name := range []string{"quoted\"name", "tab\tname", "line\nname", "-dash", "sp ace", "utf-\u00e9"} {
			g.write(name, "payload\n", 0o644)
		}
		g.compare("untracked names", gitSortedLines, "status", "--short")
		g.compareExit("stage option-like filename", "add", "--", "-dash")
		g.compareExit("stage names verbatim", "add", "-A")
		g.compare("staged names", gitSortedLines, "status", "--short")
		g.compare("paths escaped in patch headers", gitPatchText, "diff", "--cached")
	})
	t.Run("type-change", func(t *testing.T) {
		g := newGitOracle(t)
		id, err := g.provider.Resolve(g.ctx, "repo", "main")
		if err != nil {
			t.Fatal(err)
		}
		id, err = g.provider.Publish(g.ctx, "repo", "main", id, []scm.Change{{Path: "alias", Data: []byte("anchor"), Mode: fs.ModeSymlink}}, "link")
		if err != nil {
			t.Fatal(err)
		}
		mount := g.virtual.State.Mounts["/repo"]
		mount.Commit = id
		g.virtual.State.Mounts["/repo"] = mount
		if err := os.Symlink("anchor", filepath.Join(g.repository, "alias")); err != nil {
			t.Fatal(err)
		}
		g.require(g.local(g.repository, "add", "alias"))
		g.require(g.local(g.repository, "commit", "-m", "link"))
		g.compare("symlink object contents", gitExact, "show", "HEAD:alias")
		g.remove("alias")
		g.write("alias", "anchor", 0o644)
		g.compare("unstaged type change", gitSortedLines, "status", "--short")
		g.compareExit("stage type change", "add", "alias")
		g.compare("staged type change", gitSortedLines, "status", "--short")
		g.compare("type-change patch", gitPatchText, "diff", "--staged")
	})
}

func TestVirtualGitLocalCheckoutAndGuards(t *testing.T) {
	g := newGitOracle(t)
	g.require(g.local(g.repository, "checkout", "-b", "other"))
	if err := os.WriteFile(filepath.Join(g.repository, "anchor"), []byte("other branch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g.require(g.local(g.repository, "add", "anchor"))
	g.require(g.local(g.repository, "commit", "-m", "other branch"))
	base, err := g.provider.Resolve(g.ctx, "repo", "main")
	if err != nil {
		t.Fatal(err)
	}
	if err := g.provider.CreateBranch("repo", "other", base); err != nil {
		t.Fatal(err)
	}
	if _, err := g.provider.Publish(g.ctx, "repo", "other", base, []scm.Change{{Path: "anchor", Data: []byte("other branch\n")}}, "other branch"); err != nil {
		t.Fatal(err)
	}
	// Reset the fixture to the same clean branch on each side.
	g.require(g.local(g.repository, "checkout", "main"))
	g.compareExit("clean branch switch", "checkout", "other")
	g.compare("switched commit", gitExact, "show", "HEAD:anchor")
	g.write("anchor", "dirty\n", 0o644)
	g.compareExit("checkout would overwrite local edit", "checkout", "main")
	g.compareExit("stage local edit", "add", "anchor")
	g.compareExit("checkout would overwrite index", "checkout", "main")
	g.compare("failed checkout preserves index", gitPatchText, "diff", "--cached")
	g.compareExit("commit", "commit", "-m", "virtual checkout guard")
	// Git can leave an unpublished commit on its branch. The virtual policy
	// rejects that checkout so the pending publication cannot be lost.
	g.require(g.local(g.repository, "checkout", "main"))
	if g.command("checkout", "main").ok {
		t.Error("virtual checkout accepted an unpublished commit")
	}
	for _, args := range [][]string{{"merge", "main"}, {"push", "--force"}, {"checkout", "--force", "main"}} {
		if g.command(args...).ok {
			t.Errorf("virtual Git accepted unsupported command %q", args)
		}
	}
	if actual := g.virtual.State.Mounts["/repo"].Branch; actual != "other" {
		t.Errorf("rejected commands changed current branch to %q", actual)
	}
	if got := g.require(g.command("show", "HEAD:anchor")); got != "dirty\n" {
		t.Errorf("rejected commands changed pending commit: %q", got)
	}
}

func TestVirtualGitLocalGeneratedIndex(t *testing.T) {
	for _, seed := range []int64{37, 2047, 6341} {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			g := newGitOracle(t)
			rng := rand.New(rand.NewSource(seed))
			names := []string{"anchor", "group/item", "group/new", "plain"}
			exists := map[string]bool{"anchor": true, "group/item": true}
			for step := range 32 {
				name := names[rng.Intn(len(names))]
				action := rng.Intn(7)
				label := fmt.Sprintf("step %d action %d path %q", step, action, name)
				switch action {
				case 0, 1:
					g.write(name, fmt.Sprintf("edit %d\n", step), 0o644)
					exists[name] = true
				case 2:
					if exists[name] {
						g.remove(name)
						delete(exists, name)
					}
				case 3:
					g.compareExit(label, "add", "--", name)
				case 4:
					g.compareExit(label, "add", "-A")
				case 5:
					g.compareExit(label, "commit", "-m", fmt.Sprintf("checkpoint %d", step))
				case 6:
					g.compareExit(label, "add", "--", "group")
				}
				g.compare(label, gitSortedLines, "status", "--short")
				g.compare(label, gitPatchText, "diff", "--cached")
				g.compare(label, gitPatchText, "diff")
			}
			g.compare("generated history", gitSubjects, "log", "--oneline")
			g.compareExit("push generated history", "push")
			for _, name := range names {
				g.remoteBlob(name)
			}
		})
	}
}

func TestVirtualGitLocalPatchPathsAndPushConflicts(t *testing.T) {
	t.Run("separate-hunks-and-subject", func(t *testing.T) {
		g := newGitOracle(t)
		before := make([]string, 24)
		for i := range before {
			before[i] = fmt.Sprintf("line %02d", i)
		}
		g.write("anchor", strings.Join(before, "\n"), 0o644)
		g.compareExit("stage text fixture", "add", "anchor")
		g.compareExit("commit text fixture", "commit", "-m", "text fixture")
		before[1], before[22] = "early replacement", "late replacement"
		g.write("anchor", strings.Join(before, "\n"), 0o644)
		g.compare("distant edits stay separate", gitPatchText, "diff")
		g.compareExit("scope -A to explicit path", "add", "-A", "anchor")
		g.compareExit("commit multiple subject lines", "commit", "-m", "Subject line one\nSubject line two\n\nCommit body")
		g.compare("subject is the first paragraph", gitSubjects, "log", "--oneline", "-n", "2")
	})
	t.Run("scoped-all", func(t *testing.T) {
		g := newGitOracle(t)
		g.write("anchor", "first\n", 0o644)
		g.write("group/item", "second\n", 0o644)
		g.compareExit("add -A with selected path", "add", "-A", "--", "group")
		g.compare("changes outside path remain unstaged", gitSortedLines, "status", "--short")
	})
	t.Run("replace-directory-with-file", func(t *testing.T) {
		g := newGitOracle(t)
		g.remove("group/item")
		if err := os.Remove(filepath.Join(g.repository, "group")); err != nil {
			t.Fatal(err)
		}
		if err := g.virtual.Remove(g.ctx, "group", true); err != nil {
			t.Fatal(err)
		}
		g.write("group", "file in place of a directory\n", 0o644)
		g.compare("working topology", gitSortedLines, "status", "--short")
		g.compareExit("stage only replacing file", "add", "group")
		g.compare("staged topology", gitSortedLines, "status", "--short")
		g.compare("replacement patch", gitPatchText, "diff", "--cached")
		g.compareExit("commit topology", "commit", "-m", "replace tree")
		g.compare("commit removes old child", gitExact, "show", "HEAD:group/item")
		g.compare("commit provides replacing file", gitExact, "show", "HEAD:group")
		g.compareExit("publish topology", "push")
		g.remoteBlob("group")
		g.remoteBlob("group/item")
	})
	t.Run("binary-and-no-final-newline", func(t *testing.T) {
		g := newGitOracle(t)
		g.write("anchor", "changed", 0o644)
		g.write("new-binary", "bytes\x00end", 0o644)
		g.compareExit("stage binary and text", "add", "-A")
		g.compare("binary and text markers", gitPatchText, "diff", "--cached")
		g.compareExit("commit binary and text", "commit", "-m", "binary")
		g.compare("binary blob", gitExact, "show", "HEAD:new-binary")
	})
	t.Run("subdirectory-paths", func(t *testing.T) {
		g := newGitOracle(t)
		root := g.repository
		g.repository = filepath.Join(root, "group")
		if err := g.virtual.Chdir(g.ctx, "/repo/group"); err != nil {
			t.Fatal(err)
		}
		g.compare("repository-relative object", gitExact, "show", "HEAD:group/item")
		g.compare("current-directory-relative object", gitExact, "show", "HEAD:./item")
		g.compare("parent-relative object", gitExact, "show", "HEAD:../anchor")
		g.write("item", "local child\n", 0o644)
		g.compareExit("trailing slash requires a directory", "add", "--", "item/")
		g.compareExit("trailing dot requires a directory", "add", "--", "item/.")
		g.compare("rejected adds do not change index", gitPatchText, "diff", "--cached")
		g.compareExit("add current directory", "add", ".")
		g.compare("working-directory pathspec", gitPatchText, "diff", "--cached")
	})
	t.Run("non-fast-forward", func(t *testing.T) {
		g := newGitOracle(t)
		g.write("anchor", "local commit\n", 0o644)
		g.compareExit("stage local edit", "add", "anchor")
		g.compareExit("commit local edit", "commit", "-m", "local edit")
		other := filepath.Join(filepath.Dir(g.repository), "second-work")
		g.require(g.local(filepath.Dir(g.repository), "clone", g.remote, other))
		if err := os.WriteFile(filepath.Join(other, "anchor"), []byte("remote commit\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		g.require(g.local(other, "add", "anchor"))
		g.require(g.local(other, "commit", "-m", "remote edit"))
		g.require(g.local(other, "push"))
		tip, err := g.provider.Resolve(g.ctx, "repo", "main")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := g.provider.Publish(g.ctx, "repo", "main", tip, []scm.Change{{Path: "anchor", Data: []byte("remote commit\n")}}, "remote edit"); err != nil {
			t.Fatal(err)
		}
		g.compareExit("reject divergent update", "push")
		g.compare("local snapshot survives rejection", gitExact, "show", "HEAD:anchor")
		g.compare("local history survives rejection", gitSubjects, "log", "--oneline")
		g.remoteBlob("anchor")
	})
}

func TestVirtualGitLocalGeneratedPatch(t *testing.T) {
	g := newGitOracle(t)
	rng := rand.New(rand.NewSource(7879))
	base := make([]string, 48)
	for i := range base {
		base[i] = fmt.Sprintf("original line %02d", i)
	}
	g.write("anchor", strings.Join(base, "\n")+"\n", 0o644)
	g.compareExit("stage patch baseline", "add", "anchor")
	g.compareExit("commit patch baseline", "commit", "-m", "patch baseline")
	for trial := range 12 {
		next := make([]string, 0, len(base)+6)
		for _, line := range base {
			switch rng.Intn(14) {
			case 0:
				continue
			case 1:
				next = append(next, "inserted before "+line)
			case 2:
				line = "replacement for " + line
			}
			next = append(next, line)
		}
		label := fmt.Sprintf("patch trial %d", trial)
		g.write("anchor", strings.Join(next, "\n")+"\n", 0o644)
		g.compare(label, gitPatchText, "diff")
	}
}
