//go:build darwin || linux

package conformance

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// Virtual git follows git's defaults: staged renames are detected with the
// same similarity scoring, .gitignore files exclude untracked paths, and
// status lists an untracked directory once.
func TestVirtualGitDefaultRenames(t *testing.T) {
	lines := func(n int, edit map[int]string) string {
		var b strings.Builder
		for i := range n {
			line := fmt.Sprintf("line %02d of a file that is long enough to span chunks", i)
			if replacement, ok := edit[i]; ok {
				line = replacement
			}
			b.WriteString(line + "\n")
		}
		return b.String()
	}
	t.Run("similarity-threshold-and-order", func(t *testing.T) {
		g := newGitOracle(t)
		g.mkdir("d1")
		g.mkdir("d2")
		for name, content := range map[string]string{
			"z": "zz\n", "d1/f": lines(8, nil), "other": lines(8, nil), "half": lines(8, nil),
			"crlf": strings.ReplaceAll(lines(6, nil), "\n", "\r\n"), "s1": "same\n", "s2": "same\n",
		} {
			g.write(name, content, 0o644)
		}
		g.compareExit("stage fixture", "add", "-A")
		g.compareExit("commit fixture", "commit", "-m", "fixture")
		for _, name := range []string{"z", "d1/f", "other", "half", "crlf", "s1", "s2", "tool"} {
			g.remove(name)
		}
		g.write("a0", "zz\n", 0o644)
		g.write("d2/f", lines(8, map[int]string{7: "changed"}), 0o644)
		g.write("d2/g", lines(8, nil), 0o644)
		g.write("halved", lines(8, map[int]string{0: "x", 1: "y", 2: "z", 3: "w", 4: "v"}), 0o644)
		g.write("crlf2", lines(6, map[int]string{5: "edited"}), 0o644)
		g.write("s3", "same\n", 0o644)
		g.write("s2b", "same\n", 0o644)
		g.write("tool2", "run\n", 0o755)
		g.compareExit("stage renames", "add", "-A")
		g.write("a0", "zz\nmore\n", 0o644)
		g.compare("short", gitExact, "status", "--short")
		g.compare("porcelain", gitExact, "status", "--porcelain")
		g.compare("long", gitExact, "status")
		g.compare("cached", gitPatchText, "diff", "--cached")
		g.compareExit("commit renames", "commit", "-m", "renames")
		g.compare("show", func(s string) string { return gitPatchText(gitWithoutIdentity(s)) }, "show", "HEAD")
		g.compareExit("push", "push")
		g.compare("published show", func(s string) string { return gitPatchText(gitWithoutIdentity(s)) }, "show", "HEAD")
	})
	t.Run("binary-and-size-ratio", func(t *testing.T) {
		g := newGitOracle(t)
		g.write("blob", "a\x00"+lines(4, nil), 0o644)
		g.write("small", lines(2, nil), 0o644)
		g.compareExit("stage fixture", "add", "-A")
		g.compareExit("commit fixture", "commit", "-m", "fixture")
		g.remove("blob")
		g.remove("small")
		g.write("blob2", "a\x00"+lines(4, map[int]string{3: "x"}), 0o644)
		g.write("large", lines(5, nil), 0o644)
		g.compareExit("stage", "add", "-A")
		g.compare("short", gitExact, "status", "--short")
		g.compare("cached", gitPatchText, "diff", "--cached")
	})
}

func TestVirtualGitDefaultIgnoresAndUntracked(t *testing.T) {
	setup := func(t *testing.T) *gitOracle {
		g := newGitOracle(t)
		g.write(".gitignore", "/top.txt\n**/gen/\ndocs/*.tmp\n\\#hash\n# comment\n*.o\n!keep/*.o\n", 0o644)
		for _, dir := range []string{"group/gen", "docs/deep", "keep", "fresh/inner", "only", "group/new"} {
			g.mkdir(dir)
		}
		for name, content := range map[string]string{
			"top.txt": "x\n", "group/top.txt": "x\n", "group/gen/a": "a\n", "docs/a.tmp": "t\n",
			"docs/deep/b.tmp": "t\n", "#hash": "h\n", "a.o": "o\n", "keep/b.o": "o\n",
			"fresh/inner/c": "c\n", "only/x.o": "o\n", "group/new/n": "n\n", "group/.gitignore": "/new/\n",
		} {
			g.write(name, content, 0o644)
		}
		return g
	}
	t.Run("status", func(t *testing.T) {
		g := setup(t)
		g.compare("short", gitExact, "status", "--short")
		g.compare("long", gitExact, "status")
		g.repository = filepath.Join(g.repository, "group")
		if err := g.virtual.Chdir(g.ctx, "/repo/group"); err != nil {
			t.Fatal(err)
		}
		g.compare("short from subdirectory", gitExact, "status", "--short")
		g.compare("long from subdirectory", gitExact, "status")
	})
	t.Run("add", func(t *testing.T) {
		g := setup(t)
		g.compareExit("add docs", "add", "docs")
		g.compare("after docs", gitExact, "status", "--short")
		g.compareExit("add ignored and plain", "add", "only/x.o", "group/top.txt")
		g.compare("plain staged", gitExact, "status", "--short")
		g.compareExit("add inside ignored directory", "add", "group/gen/a")
		g.compareExit("add all", "add", "-A")
		g.compare("after add all", gitExact, "status", "--short")
		g.compare("cached", gitPatchText, "diff", "--cached")
	})
}
