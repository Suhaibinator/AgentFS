//go:build darwin || linux

package conformance

import (
	"path/filepath"
	"testing"
)

func TestGitAddQuotedGlobPathspec(t *testing.T) {
	t.Run("stages nested and hidden files", func(t *testing.T) {
		g := newGitOracle(t)
		g.mkdir("group/nested")
		g.write(".hidden.txt", "hidden\n", 0o644)
		g.write("group/nested/file.txt", "nested\n", 0o644)
		g.write("group/other", "other\n", 0o644)
		g.compareExit("quoted star", "add", "*.txt")
		g.compare("only text files staged", gitExact, "status", "--short")
	})
	t.Run("stages tracked deletion once", func(t *testing.T) {
		g := newGitOracle(t)
		g.compareExit("unchanged match", "add", "group/ite?")
		g.remove("group/item")
		g.compareExit("stage removal", "add", "group/ite?")
		g.compare("tracked deletion staged", gitExact, "status", "--short")
		g.compareExit("deleted path no longer matches", "add", "group/ite?")
	})
	t.Run("skips ignored wildcard matches", func(t *testing.T) {
		g := newGitOracle(t)
		g.mkdir("ignored")
		g.write(".gitignore", "ignored/\n", 0o644)
		g.write("ignored/file.txt", "ignored\n", 0o644)
		g.write("wanted.txt", "wanted\n", 0o644)
		g.compareExit("abort when one pathspec matches only ignored paths", "add", "wanted.txt", "ignored/*.txt")
		g.compare("unmatched glob stages nothing", gitExact, "status", "--short")
		g.compareExit("stage matching unignored paths", "add", "*.txt")
		g.compare("ignored stays unstaged", gitExact, "status", "--short")
	})
	t.Run("scopes the glob to the current or explicit directory", func(t *testing.T) {
		g := newGitOracle(t)
		g.write("outside.txt", "outside\n", 0o644)
		g.write("group/inside.txt", "inside\n", 0o644)
		g.repository = filepath.Join(g.repository, "group")
		if err := g.virtual.Chdir(g.ctx, "/repo/group"); err != nil {
			t.Fatal(err)
		}
		g.compareExit("stage from current directory", "add", "*.txt")
		g.compare("outside path stays unstaged", gitExact, "status", "--short")
		g.compareExit("stage from parent directory", "add", "../*.txt")
		g.compare("both paths staged", gitExact, "status", "--short")
	})
	t.Run("handles literal glob characters", func(t *testing.T) {
		g := newGitOracle(t)
		g.mkdir("do?")
		g.mkdir("dog")
		g.write("do?/literal", "directory\n", 0o644)
		g.write("dog/other", "other\n", 0o644)
		g.write("literal*.txt", "literal\n", 0o644)
		g.write("literalx.txt", "other\n", 0o644)
		g.compareExit("directory pathspec matches literal directory", "add", "do?/")
		g.compareExit("backslash escapes wildcard", "add", `literal\*.txt`)
		g.compare("only literal paths staged", gitExact, "status", "--short")
	})
	t.Run("question mark matches one byte", func(t *testing.T) {
		g := newGitOracle(t)
		g.write("x.md", "one byte\n", 0o644)
		g.write("é.md", "two bytes\n", 0o644)
		g.compareExit("one byte", "add", "?.md")
		g.compare("one byte staged", gitExact, "status", "--short")
		g.compareExit("two bytes", "add", "??.md")
		g.compare("two bytes staged", gitExact, "status", "--short")
	})
}
