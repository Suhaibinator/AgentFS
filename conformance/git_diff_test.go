//go:build darwin || linux

package conformance

import (
	"fmt"
	"path/filepath"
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
		{"--name-only", "--", "group", "untracked"}, {"--name-only", "--", "missing"},
		{"--name-only", "--", "group/", "two words/"}, {"--name-only", "--", "group/item", "group/item/", "two *"},
		{"--cached", "--name-status", "--", "tool"}, {"--cached", "--name-status", "--", "copy"},
		{"--cached", "--name-status", "--", "copy", "tool"},
		{"--cached", "-U0", "--", "group/item"}, {"--unified=1", "--", "two words"},
		{"--name-only", "-z", "--diff-filter=M"}, {"--name-status", "--diff-filter", "d"},
		{"--exit-code", "--diff-filter=A"}, {"--quiet", "--diff-filter=D"}, {"--quiet", "--diff-filter=m", "--", "group"},
		{"--cached", "--name-status", "--diff-filter=R"}, {"--cached", "--name-only", "-z", "--diff-filter=Ar"},
		{"--cached", "--exit-code", "--diff-filter=R"}, {"--cached", "--exit-code", "--diff-filter=D"},
		{"--cached", "--name-only", "--diff-filter=R", "--", "copy"},
		{"--cached", "--name-status", "--diff-filter=AD", "--", "copy"},
		{"--cached", "--name-status", "--diff-filter=AMR", "--diff-filter=m"},
		{"--name-status", "--diff-filter=M*"}, {"--cached", "--name-status", "--diff-filter=R*"},
		{"--cached", "--name-status", "--exit-code", "--diff-filter=D*"},
	} {
		compare(args...)
	}
	// Git 2.53 disabled rename detection under --quiet. The pinned Git
	// 2.47.3 detects renames and returns the same status as --exit-code.
	// On newer hosts suppress only the native output, keeping its status
	// and diagnostics and checking that AgentFS itself stays quiet.
	version := g.require(g.local(g.repository, "--version"))
	var major, minor int
	if _, err := fmt.Sscanf(version, "git version %d.%d", &major, &minor); err != nil {
		t.Fatalf("unexpected Git version %q", version)
	}
	if major > 2 || major == 2 && minor >= 53 {
		want := g.local(g.repository, "diff", "--cached", "--exit-code", "--diff-filter=R")
		want.output = ""
		if got := g.command("diff", "--cached", "--quiet", "--diff-filter=R"); got != want {
			t.Errorf("quiet rename filter: got %+v, want %+v", got, want)
		}
	} else {
		compare("--cached", "--quiet", "--diff-filter=R")
	}
	g.repository = filepath.Join(g.repository, "group")
	if err := g.virtual.Chdir(g.ctx, "/repo/group"); err != nil {
		t.Fatal(err)
	}
	for _, paths := range [][]string{nil, {"."}, {"*"}, {"../*"}, {"../two words"}, {"item/"}, {"../gr*/i?em"}} {
		compare(append([]string{"--name-status", "--"}, paths...)...)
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
		"echo updated >>a.txt; echo changed >>dir/a.txt; git diff -U0 -- dir/",
		"echo updated >>a.txt; echo changed >>dir/a.txt; git diff --unified=1 -- 'dir/*.txt'",
		"echo updated >>a.txt; echo changed >>dir/a.txt; git diff -U0 -U3 -- '*.txt'",
		"echo updated >>a.txt; git add a.txt; git diff -U0 --cached -- a.txt",
		"echo updated >>a.txt; git diff --quiet -- dir",
		"echo updated >>a.txt; git diff --name-only -- a.txt a.txt",
		"mv a.txt ./-q; git add -A; git diff --cached --name-status -- -q",
		"mv a.txt dir/renamed; git add -A; git diff --cached --name-status -- dir",
		"mv a.txt dir/renamed; git add -A; git diff --cached --name-status -- a.txt dir",
		"mv a.txt dir/renamed; git add -A; git diff --cached -U0 -- dir",
		"rm b.txt; echo changed >>a.txt; git diff --diff-filter=M --name-only -z -- '*.txt'",
		"mv a.txt renamed; git add -A; git diff --cached --diff-filter=R",
		"git diff --diff-filter=MZ",
		"git diff --diff-filter",
		"git diff -- ''",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, linuxGit: true, prime: true, script: script})
		})
	}
}
