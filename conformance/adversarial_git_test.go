//go:build darwin || linux

package conformance

import (
	"fmt"
	"path/filepath"
	"testing"
)

// git status --short and -s print paths relative to the current directory.
// Porcelain output stays relative to the repository root.
func TestAdversarialGitStatusFromSubdirectory(t *testing.T) {
	g := newGitOracle(t)
	g.write("anchor", "changed\n", 0o644)
	g.write("group/item", "changed\n", 0o644)
	g.write("group/new", "new\n", 0o644)
	g.repository = filepath.Join(g.repository, "group")
	if err := g.virtual.Chdir(g.ctx, "/repo/group"); err != nil {
		t.Fatal(err)
	}
	g.compare("short from subdirectory", gitExact, "status", "--short")
	g.compare("porcelain from subdirectory", gitExact, "status", "--porcelain")
	g.compareExit("stage subdirectory", "add", ".")
	g.compare("short after staging", gitExact, "status", "-s")
}

// A local commit moves the checked-out branch. Naming the branch must read
// the new commit, as HEAD does.
func TestAdversarialGitShowBranchWithLocalCommit(t *testing.T) {
	g := newGitOracle(t)
	g.write("anchor", "local\n", 0o644)
	g.compareExit("stage", "add", "anchor")
	g.compareExit("commit", "commit", "-m", "local")
	g.compare("HEAD", gitExact, "show", "HEAD:anchor")
	g.compare("branch name", gitExact, "show", "main:anchor")
}

// git log has no default count.
func TestAdversarialGitLogDefaultCount(t *testing.T) {
	g := newGitOracle(t)
	for i := range 11 {
		g.write("anchor", fmt.Sprintf("version %d\n", i), 0o644)
		g.compareExit("stage", "add", "anchor")
		g.compareExit("commit", "commit", "-m", fmt.Sprintf("commit %d", i))
	}
	g.compare("all commits", gitSubjects, "log", "--oneline")
}

func TestAdversarialGitOptionSpellings(t *testing.T) {
	g := newGitOracle(t)
	// -n accepts an attached count, like -n5 for head.
	g.compare("attached count", gitSubjects, "log", "-n1", "--oneline")
	// HEAD:<directory> names a tree, which git show lists.
	g.compare("tree object", gitExact, "show", "HEAD:group")
}

// Long-format status. The oracle repository tracks origin/main, which is the
// natural counterpart of the mount's published branch.
func TestAdversarialGitLongStatus(t *testing.T) {
	g := newGitOracle(t)
	g.compare("clean", gitExact, "status")
	g.write("anchor", "changed\n", 0o644)
	g.remove("group/item")
	g.write("fresh", "new\n", 0o644)
	g.compare("unstaged and untracked", gitExact, "status")
	g.compareExit("stage", "add", "anchor")
	g.compare("staged and unstaged", gitExact, "status")
	g.compareExit("commit", "commit", "-m", "local")
	g.compare("ahead of upstream", gitExact, "status")
}
