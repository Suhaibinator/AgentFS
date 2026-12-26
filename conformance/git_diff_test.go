//go:build darwin || linux

package conformance

import (
	"runtime"
	"testing"
)

func TestGitDiffReviewModes(t *testing.T) {
	g := newGitOracle(t)
	compare := func(args ...string) {
		t.Helper()
		args = append([]string{"diff"}, args...)
		want, got := g.local(g.repository, args...), g.command(args...)
		if got != want {
			t.Errorf("git %q: got %+v, want %+v", args, got, want)
		}
	}
	compare("--quiet")
	compare("--cached", "--name-only", "--exit-code")
	g.remove("tool")
	g.write("copy", "run\n", 0o644)
	g.write("two words", "space\n", 0o644)
	g.write("line\nbreak", "newline\n", 0o644)
	g.write("group/item", "staged\n", 0o644)
	g.compareExit("stage", "add", "-A")
	g.write("group/item", "updated\n", 0o644)
	g.remove("two words")
	g.write("untracked", "outside index\n", 0o644)
	for _, args := range [][]string{
		{"--name-only"}, {"--name-status", "-z"}, {"--quiet"}, {"--name-only", "--exit-code"},
		{"--staged", "--name-only"}, {"--name-only", "--cached", "-z"},
		{"--name-status", "--cached"}, {"--staged", "-z", "--name-status", "--exit-code"},
		{"--cached", "--quiet"}, {"--quiet", "--name-status"}, {"--exit-code", "--quiet"},
	} {
		compare(args...)
	}
}

func TestLinuxCacheGitDiffReview(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux Git command matrix")
	}
	for _, script := range []string{
		"echo new >untracked; git diff --quiet",
		"echo changed >b.txt; git diff --exit-code",
		"echo changed >a.txt; git add a.txt; git diff --cached --quiet",
		"echo changed >a.txt; git add a.txt; git diff --exit-code --name-only",
		"echo added >>a.txt; rm b.txt; git diff --name-status --exit-code",
		"echo added >>a.txt; git add a.txt; echo newer >>a.txt; git diff --name-only; git diff --staged -z --name-status",
		"mv a.txt renamed; echo extra >>renamed; git add -A; git diff --cached --name-status",
		"mv a.txt 'two\nlines'; git add -A; git diff --cached --name-only -z",
		"git diff --name-only --name-status",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, linuxGit: true, prime: true, script: script})
		})
	}
}
