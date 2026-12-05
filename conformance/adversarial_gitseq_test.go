//go:build darwin || linux

package conformance

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

// mkdir creates a directory in both repositories.
func (g *gitOracle) mkdir(name string) {
	g.t.Helper()
	if err := os.MkdirAll(filepath.Join(g.repository, name), 0o755); err != nil {
		g.t.Fatal(err)
	}
	if err := g.virtual.Mkdir(g.ctx, name, true); err != nil {
		g.t.Fatal(err)
	}
}

// chmod changes a file mode in both repositories without changing content.
func (g *gitOracle) chmod(name string, mode os.FileMode) {
	g.t.Helper()
	data, err := os.ReadFile(filepath.Join(g.repository, name))
	if err != nil {
		g.t.Fatal(err)
	}
	g.write(name, string(data), mode)
}

// compareLocal compares virtual Git with local Git run with different local
// arguments, such as a -c override of the oracle's configuration.
func (g *gitOracle) compareLocal(label string, normalize func(string) string, local []string, args ...string) {
	g.t.Helper()
	want, got := g.local(g.repository, local...), g.command(args...)
	if want.ok != got.ok || (want.ok && normalize(want.output) != normalize(got.output)) {
		g.t.Errorf("%s git %q\nvirtual (success %v): %q %s\nlocal %q (success %v): %q %s", label, args, got.ok, got.output, got.diagnostics, local, want.ok, want.output, want.diagnostics)
	}
}

var gitHash = regexp.MustCompile(`\b[0-9a-f]{7,64}\b`)

// gitHashes replaces object names, which differ between implementations.
func gitHashes(s string) string { return gitHash.ReplaceAllString(s, "HASH") }

var gitIdentity = regexp.MustCompile(`(?m)^(Author|Date):.*$`)

// gitIdentityLines keeps the Author and Date lines but not their values.
func gitIdentityLines(s string) string { return gitIdentity.ReplaceAllString(gitHashes(s), "$1:") }

// gitWithoutIdentity drops the Author and Date lines, comparing the rest of
// the commit layout.
func gitWithoutIdentity(s string) string {
	var lines []string
	for line := range strings.SplitSeq(gitHashes(s), "\n") {
		if !gitIdentity.MatchString(line) {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

func TestAdversarialGitSequences(t *testing.T) {
	t.Run("worktree-deletion", func(t *testing.T) {
		g := newGitOracle(t)
		g.remove("group/item")
		g.compare("short", gitExact, "status", "--short")
		g.compare("long", gitExact, "status")
		g.compare("patch", gitPatchText, "diff")
		g.compareExit("stage", "add", "group/item")
		g.compare("staged short", gitExact, "status", "--short")
		g.compare("staged patch", gitPatchText, "diff", "--cached")
		g.compare("nothing unstaged", gitPatchText, "diff")
	})
	t.Run("delete-whole-directory", func(t *testing.T) {
		g := newGitOracle(t)
		g.remove("group/item")
		if err := os.Remove(filepath.Join(g.repository, "group")); err != nil {
			t.Fatal(err)
		}
		if err := g.virtual.Remove(g.ctx, "group", true); err != nil {
			t.Fatal(err)
		}
		g.compare("short", gitExact, "status", "--short")
		g.compareExit("stage directory removal", "add", "group")
		g.compare("staged", gitExact, "status", "--short")
	})
	t.Run("rename-by-hand", func(t *testing.T) {
		g := newGitOracle(t)
		g.remove("anchor")
		g.write("renamed", "initial\n", 0o644)
		g.compare("before staging", gitExact, "status", "--short")
		g.compareExit("stage all", "add", "-A")
		g.compare("after staging", gitExact, "status", "--short")
		g.compare("long", gitExact, "status")
		g.compare("cached patch", gitPatchText, "diff", "--cached")
		g.compareExit("commit", "commit", "-m", "rename")
		g.compare("clean", gitExact, "status", "--short")
	})
	t.Run("mode-only-change", func(t *testing.T) {
		g := newGitOracle(t)
		g.chmod("tool", 0o755)
		g.compare("short", gitExact, "status", "--short")
		g.compare("long", gitExact, "status")
		g.compare("patch", gitPatchText, "diff")
		g.compareExit("stage", "add", "tool")
		g.compare("cached patch", gitPatchText, "diff", "--cached")
		g.compareExit("commit", "commit", "-m", "mode")
		g.chmod("tool", 0o644)
		g.compare("mode back", gitPatchText, "diff")
	})
	t.Run("mode-and-content-change", func(t *testing.T) {
		g := newGitOracle(t)
		g.write("tool", "run fast\n", 0o755)
		g.compare("patch", gitPatchText, "diff")
	})
	t.Run("binary-file", func(t *testing.T) {
		g := newGitOracle(t)
		g.write("blob.bin", "a\x00b\n", 0o644)
		g.compare("untracked", gitExact, "status", "--short")
		g.compareExit("stage", "add", "blob.bin")
		g.compare("cached new binary", gitPatchText, "diff", "--cached")
		g.compareExit("commit", "commit", "-m", "binary")
		g.write("blob.bin", "a\x00c\n", 0o644)
		g.compare("modified binary", gitPatchText, "diff")
		g.write("anchor", "x\x00y\n", 0o644)
		g.compare("text becomes binary", gitPatchText, "diff")
	})
	t.Run("nested-new-directories", func(t *testing.T) {
		g := newGitOracle(t)
		g.mkdir("x/y")
		g.write("x/y/z", "deep\n", 0o644)
		g.write("x/top", "top\n", 0o644)
		g.mkdir("emptynew/inner")
		g.compare("all untracked", gitExact, "status", "--short")
		g.compareLocal("default untracked mode collapses directories", gitExact,
			[]string{"-c", "status.showUntrackedFiles=normal", "status", "--short"}, "status", "--short")
		g.compareLocal("default untracked mode in long status", gitExact,
			[]string{"-c", "status.showUntrackedFiles=normal", "status"}, "status")
		g.compareExit("stage subdirectory", "add", "x/y")
		g.compare("partly staged", gitExact, "status", "--short")
		g.compare("cached", gitPatchText, "diff", "--cached")
	})
	t.Run("default-rename-detection", func(t *testing.T) {
		g := newGitOracle(t)
		g.remove("anchor")
		g.write("renamed", "initial\n", 0o644)
		g.compareExit("stage all", "add", "-A")
		g.compareLocal("status detects renames by default", gitExact,
			[]string{"-c", "diff.renames=true", "status", "--short"}, "status", "--short")
		g.compareLocal("diff detects renames by default", gitPatchText,
			[]string{"-c", "diff.renames=true", "diff", "--cached"}, "diff", "--cached")
	})
	t.Run("file-becomes-directory", func(t *testing.T) {
		g := newGitOracle(t)
		g.remove("anchor")
		g.mkdir("anchor")
		g.write("anchor/inside", "inside\n", 0o644)
		g.compare("short", gitExact, "status", "--short")
		g.compareExit("stage", "add", "-A")
		g.compare("staged", gitExact, "status", "--short")
		g.compare("cached", gitPatchText, "diff", "--cached")
	})
	t.Run("directory-becomes-file", func(t *testing.T) {
		g := newGitOracle(t)
		g.remove("group/item")
		if err := os.Remove(filepath.Join(g.repository, "group")); err != nil {
			t.Fatal(err)
		}
		if err := g.virtual.Remove(g.ctx, "group", true); err != nil {
			t.Fatal(err)
		}
		g.write("group", "now a file\n", 0o644)
		g.compare("short", gitExact, "status", "--short")
		g.compareExit("stage", "add", "-A")
		g.compare("staged", gitExact, "status", "--short")
		g.compare("cached", gitPatchText, "diff", "--cached")
	})
	t.Run("staged-then-reverted", func(t *testing.T) {
		g := newGitOracle(t)
		g.write("anchor", "changed\n", 0o644)
		g.compareExit("stage", "add", "anchor")
		g.write("anchor", "initial\n", 0o644)
		g.compare("short", gitExact, "status", "--short")
		g.compare("long", gitExact, "status")
		g.compare("unstaged reverts", gitPatchText, "diff")
		g.compare("staged change", gitPatchText, "diff", "--cached")
		g.compareExit("restage", "add", "anchor")
		g.compare("clean again", gitExact, "status", "--short")
		g.compareExit("commit nothing", "commit", "-m", "nothing")
	})
	t.Run("added-then-deleted", func(t *testing.T) {
		g := newGitOracle(t)
		g.write("fresh", "fresh\n", 0o644)
		g.compareExit("stage", "add", "fresh")
		g.remove("fresh")
		g.compare("short", gitExact, "status", "--short")
		g.compare("long", gitExact, "status")
		g.compare("patch", gitPatchText, "diff")
	})
	t.Run("no-final-newline", func(t *testing.T) {
		g := newGitOracle(t)
		g.write("anchor", "initial\nmore", 0o644)
		g.compare("added unterminated line", gitPatchText, "diff")
		g.compareExit("stage", "add", "anchor")
		g.compareExit("commit", "commit", "-m", "unterminated")
		g.write("anchor", "initial\nmore\n", 0o644)
		g.compare("terminated", gitPatchText, "diff")
		g.write("anchor", "", 0o644)
		g.compare("emptied", gitPatchText, "diff")
	})
	t.Run("empty-files", func(t *testing.T) {
		g := newGitOracle(t)
		g.write("empty", "", 0o644)
		g.compareExit("stage", "add", "empty")
		g.compare("cached empty file", gitPatchText, "diff", "--cached")
		g.compareExit("commit", "commit", "-m", "empty")
		g.write("empty", "now\n", 0o644)
		g.compare("filled", gitPatchText, "diff")
		g.remove("empty")
		g.compare("deleted empty", gitPatchText, "diff")
	})
	t.Run("path-ordering-and-quoting", func(t *testing.T) {
		g := newGitOracle(t)
		g.mkdir("a")
		for _, name := range []string{"a.b", "a/b", "a0", "a-b", "B", "café", "tab\there", "quote\"d"} {
			g.write(name, name+"\n", 0o644)
		}
		g.compare("untracked", gitExact, "status", "--short")
		g.compare("porcelain", gitExact, "status", "--porcelain")
		g.compareExit("stage", "add", "-A")
		g.compare("staged", gitExact, "status", "--short")
		g.compare("long", gitExact, "status")
		g.compare("cached", gitPatchText, "diff", "--cached")
	})
	t.Run("add-pathspec-forms", func(t *testing.T) {
		g := newGitOracle(t)
		g.write("group/item", "changed\n", 0o644)
		g.write("anchor", "changed\n", 0o644)
		g.compareExit("missing path", "add", "missing")
		g.compare("missing path stages nothing", gitExact, "status", "--short")
		g.compareExit("dot slash", "add", "./anchor")
		g.compareExit("trailing slash", "add", "group/")
		g.compare("staged", gitExact, "status", "--short")
		g.compareExit("duplicate", "add", "anchor", "anchor")
		g.compareExit("file with slash", "add", "anchor/")
	})
	t.Run("commit-message-cleanup", func(t *testing.T) {
		g := newGitOracle(t)
		for i, message := range []string{"\n\nleading blank lines", "subject\ncontinued", "trailing   ", "  indented", "one\n\n\n\nbody\n\n"} {
			g.write("anchor", strings.Repeat("x", i+1)+"\n", 0o644)
			g.compareExit("stage", "add", "anchor")
			g.compareExit("commit", "commit", "-m", message)
			g.compare("subject "+message, gitSubjects, "log", "--oneline", "-n", "1")
			g.compare("full message "+message, gitWithoutIdentity, "log", "-n", "1")
		}
	})
	t.Run("log-and-show-format", func(t *testing.T) {
		g := newGitOracle(t)
		g.compare("published log identity", gitIdentityLines, "log", "-n", "1")
		g.compare("published log layout", gitWithoutIdentity, "log", "-n", "1")
		g.write("anchor", "local\n", 0o644)
		g.compareExit("stage", "add", "anchor")
		g.compareExit("commit", "commit", "-m", "local change")
		g.compare("local log identity", gitIdentityLines, "log", "-n", "1")
		g.compare("local log layout", gitWithoutIdentity, "log", "-n", "1")
		g.compare("two commits layout", gitWithoutIdentity, "log", "-n", "2")
		g.compare("show HEAD", func(s string) string { return gitPatchText(gitWithoutIdentity(s)) }, "show", "HEAD")
		g.compare("show identity", func(s string) string { return gitPatchText(gitIdentityLines(s)) }, "show")
	})
	t.Run("subdirectory-relative-paths", func(t *testing.T) {
		g := newGitOracle(t)
		g.write("anchor", "changed\n", 0o644)
		g.write("group/item", "changed\n", 0o644)
		g.write("fresh", "new\n", 0o644)
		g.repository = filepath.Join(g.repository, "group")
		if err := g.virtual.Chdir(g.ctx, "/repo/group"); err != nil {
			t.Fatal(err)
		}
		g.compare("long status", gitExact, "status")
		g.compare("diff paths stay root relative", gitPatchText, "diff")
		g.compareExit("add parent path", "add", "../anchor")
		g.compare("after parent add", gitExact, "status", "--short")
		g.compareExit("add all from subdirectory", "add", "-A")
		g.compare("after add all", gitExact, "status", "--short")
		g.compare("long after add all", gitExact, "status")
	})
	t.Run("ahead-by-two", func(t *testing.T) {
		g := newGitOracle(t)
		for _, content := range []string{"one\n", "two\n"} {
			g.write("anchor", content, 0o644)
			g.compareExit("stage", "add", "anchor")
			g.compareExit("commit", "commit", "-m", content)
		}
		g.write("tool", "changed\n", 0o644)
		g.compare("long", gitExact, "status")
		g.compare("porcelain", gitExact, "status", "--porcelain")
		g.compare("branches", gitExact, "branch", "--list")
		g.compareExit("push", "push")
		g.compare("after push", gitExact, "status")
		g.compare("missing blob", gitExact, "show", "HEAD:missing")
		g.compare("deleted path", gitExact, "show", "HEAD:group/missing")
	})
}

// snapshot persists the virtual session and reopens it, as a worker does
// between exec calls.
func (g *gitOracle) snapshot() {
	g.t.Helper()
	g.virtual.State.Prune()
	encoded, err := json.Marshal(g.virtual.State)
	if err != nil {
		g.t.Fatal(err)
	}
	var restored vfs.State
	if err := json.Unmarshal(encoded, &restored); err != nil {
		g.t.Fatal(err)
	}
	if g.virtual, err = vfs.Open(&restored, map[string]scm.Provider{"memory": g.provider}); err != nil {
		g.t.Fatal(err)
	}
}

// shell runs a virtual shell script that must succeed.
func (g *gitOracle) shell(script string) {
	g.t.Helper()
	var stdout, stderr bytes.Buffer
	status, err := g.engine.Run(g.ctx, g.virtual, script, &stdout, &stderr)
	if err != nil || status != 0 {
		g.t.Fatalf("%q: status %d, %v, stderr %q", script, status, err, stderr.String())
	}
}

// Each step persists and reopens the session, and edits made through the
// virtual shell mirror edits made on the local checkout.
func TestAdversarialGitShellSnapshots(t *testing.T) {
	g := newGitOracle(t)
	g.chmod("tool", 0o755)
	g.snapshot()
	g.compareExit("stage mode", "add", "tool")
	g.snapshot()
	g.compareExit("commit mode", "commit", "-m", "executable")
	g.snapshot()

	// mv group grp && cp tool tool2 && sed -i 's/initial/edited/' anchor
	if err := os.Rename(filepath.Join(g.repository, "group"), filepath.Join(g.repository, "grp")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(g.repository, "tool2"), []byte("run\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(g.repository, "anchor"), []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g.shell("mv group grp && cp tool tool2 && sed -i 's/initial/edited/' anchor")
	g.snapshot()
	g.compare("after shell edits", gitExact, "status", "--short")
	g.snapshot()
	g.compare("working patch", gitPatchText, "diff")
	g.compareExit("stage all", "add", "-A")
	g.snapshot()
	g.compare("staged", gitExact, "status", "--short")
	g.compare("staged patch", gitPatchText, "diff", "--cached")
	g.snapshot()

	// apply_patch renames the executable and edits it.
	if err := os.Remove(filepath.Join(g.repository, "tool2")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(g.repository, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(g.repository, "bin", "tool"), []byte("run fast\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	g.shell("apply_patch <<'PATCH'\n*** Begin Patch\n*** Update File: tool2\n*** Move to: bin/tool\n@@\n-run\n+run fast\n*** End Patch\nPATCH\n")
	g.snapshot()
	g.compare("after patch", gitExact, "status", "--short")
	g.compare("patch working diff", gitPatchText, "diff")
	g.compareExit("commit", "commit", "-m", "shell edits")
	g.snapshot()
	g.compare("after commit", gitExact, "status", "--short")
	g.compare("history", gitSubjects, "log", "--oneline")
	g.compareExit("push", "push")
	g.snapshot()
	g.compare("after push", gitExact, "status")
	g.compare("pushed executable", gitExact, "show", "HEAD:tool")
	g.compareExit("stage rest", "add", "-A")
	g.snapshot()
	g.compare("final", gitExact, "status", "--short")
	g.compare("final cached", gitPatchText, "diff", "--cached")
}

// git status and git add honor .gitignore files, including nested ones and
// negated patterns. Explicitly adding an ignored path fails.
func TestAdversarialGitIgnore(t *testing.T) {
	setup := func(t *testing.T) *gitOracle {
		g := newGitOracle(t)
		g.write(".gitignore", "*.log\nbuild/\n!keep.log\n", 0o644)
		g.mkdir("build/deep")
		g.mkdir("group/build")
		g.write("a.log", "log\n", 0o644)
		g.write("keep.log", "keep\n", 0o644)
		g.write("build/out", "out\n", 0o644)
		g.write("build/deep/x", "x\n", 0o644)
		g.write("group/build/y", "y\n", 0o644)
		g.write("group/z.log", "z\n", 0o644)
		g.write("group/item", "changed\n", 0o644)
		return g
	}
	t.Run("short-status", func(t *testing.T) {
		setup(t).compare("ignored files are not untracked", gitExact, "status", "--short")
	})
	t.Run("porcelain-status", func(t *testing.T) {
		setup(t).compare("ignored files are not untracked", gitExact, "status", "--porcelain")
	})
	t.Run("long-status", func(t *testing.T) {
		setup(t).compare("ignored files are not untracked", gitExact, "status")
	})
	t.Run("add-all", func(t *testing.T) {
		g := setup(t)
		g.compareExit("add all", "add", "-A")
		g.compare("add all skips ignored", gitExact, "status", "--short")
		g.compare("cached", gitPatchText, "diff", "--cached")
	})
	t.Run("add-dot", func(t *testing.T) {
		g := setup(t)
		g.compareExit("add dot", "add", ".")
		g.compare("add dot skips ignored", gitExact, "status", "--short")
	})
	t.Run("add-ignored-file", func(t *testing.T) {
		g := setup(t)
		g.compareExit("explicit ignored path", "add", "a.log")
		g.compare("ignored path not staged", gitExact, "status", "--short")
	})
	t.Run("add-ignored-directory", func(t *testing.T) {
		g := setup(t)
		g.compareExit("explicit ignored directory", "add", "build")
		g.compare("ignored directory not staged", gitExact, "status", "--short")
	})
	t.Run("nested-gitignore-does-not-untrack", func(t *testing.T) {
		g := newGitOracle(t)
		g.write("group/.gitignore", "item\nnew\n", 0o644)
		g.write("group/item", "changed\n", 0o644)
		g.write("group/new", "new\n", 0o644)
		g.compare("tracked file stays tracked", gitExact, "status", "--short")
		g.compareExit("add group", "add", "group")
		g.compare("staged", gitExact, "status", "--short")
	})
	// Git skips one UTF-8 byte order mark at the start of a .gitignore file,
	// as Windows tools write it, but not a second one or one on a later line.
	t.Run("byte-order-mark", func(t *testing.T) {
		g := newGitOracle(t)
		g.write(".gitignore", "\ufeffa.log\n", 0o644)
		g.write("group/.gitignore", "\ufeff\ufeffb.log\nc.log\n\ufeffd.log\n", 0o644)
		for _, name := range []string{"a.log", "group/a.log", "group/b.log", "group/c.log", "group/d.log"} {
			g.write(name, "log\n", 0o644)
		}
		g.compare("ignored files are not untracked", gitExact, "status", "--short")
		g.compareExit("add all", "add", "-A")
		g.compare("add all skips ignored", gitExact, "status", "--short")
	})
	t.Run("commit-and-push-skip-ignored", func(t *testing.T) {
		g := setup(t)
		g.compareExit("add all", "add", "-A")
		g.compareExit("commit", "commit", "-m", "ignore")
		g.compareExit("push", "push")
		for _, name := range []string{"a.log", "build/out", "keep.log", ".gitignore"} {
			g.remoteBlob(name)
		}
	})
}
