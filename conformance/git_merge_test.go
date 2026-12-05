//go:build darwin || linux

package conformance

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
)

// applyLocal makes changes in the local work tree and stages them.
func (g *gitOracle) applyLocal(changes []scm.Change) {
	g.t.Helper()
	for _, change := range changes {
		p := filepath.Join(g.repository, change.Path)
		if change.Delete {
			if err := os.Remove(p); err != nil {
				g.t.Fatal(err)
			}
			continue
		}
		mode := change.Mode
		if mode == 0 {
			mode = 0o644
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			g.t.Fatal(err)
		}
		if err := os.WriteFile(p, change.Data, mode); err != nil {
			g.t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			g.t.Fatal(err)
		}
	}
	g.require(g.local(g.repository, "add", "-A"))
}

// merge commits main and feature changes on branches from the current commit
// and merges feature into main on both sides, checking the merge out on the
// virtual mount. result holds the merge's changes to main's tree, so the
// merge can resolve conflicts or change files neither branch changed.
func (g *gitOracle) merge(main, feature, result []scm.Change) {
	g.t.Helper()
	g.require(g.local(g.repository, "checkout", "-q", "-b", "feature"))
	g.applyLocal(feature)
	g.require(g.local(g.repository, "commit", "-q", "--allow-empty", "-m", "feature edit"))
	g.require(g.local(g.repository, "checkout", "-q", "main"))
	g.applyLocal(main)
	g.require(g.local(g.repository, "commit", "-q", "--allow-empty", "-m", "main edit"))
	g.require(g.local(g.repository, "merge", "-q", "-s", "ours", "--no-ff", "--no-commit", "feature"))
	g.applyLocal(result)
	g.require(g.local(g.repository, "commit", "-q", "-m", "Merge feature"))

	mount := g.virtual.State.Mounts["/repo"]
	if err := g.provider.CreateBranch("repo", "feature", mount.Commit); err != nil {
		g.t.Fatal(err)
	}
	second, err := g.provider.Publish(g.ctx, "repo", "feature", mount.Commit, feature, "feature edit")
	if err != nil {
		g.t.Fatal(err)
	}
	first, err := g.provider.Publish(g.ctx, "repo", "main", mount.Commit, main, "main edit")
	if err != nil {
		g.t.Fatal(err)
	}
	mount.Commit, err = g.provider.PublishMerge(g.ctx, "repo", "main", []string{first, second}, result, "Merge feature")
	if err != nil {
		g.t.Fatal(err)
	}
	g.virtual.State.Mounts["/repo"] = mount
}

func gitMergeText(s string) string { return gitPatchText(gitWithoutIdentity(s)) }

// numbered returns n numbered lines, replacing the lines given by index.
func numbered(n int, replace map[int]string) string {
	var text strings.Builder
	for i := range n {
		line, ok := replace[i]
		if !ok {
			line = "  line " + string(rune('a'+i%26)) + strings.Repeat("x", i/26)
		}
		text.WriteString(line + "\n")
	}
	return text.String()
}

func TestGitMergeCommits(t *testing.T) {
	t.Run("clean", func(t *testing.T) {
		g := newGitOracle(t)
		edit := []scm.Change{{Path: "anchor", Data: []byte("feature edit\n")}}
		g.merge([]scm.Change{{Path: "group/item", Data: []byte("main edit\n")}}, edit, edit)
		g.compare("log parents", gitWithoutIdentity, "log", "-n", "1")
		g.compare("log identity", gitIdentityLines, "log", "-n", "1")
		g.compare("log one line", gitSubjects, "log", "--oneline", "-n", "1")
		g.compare("show without patch", gitMergeText, "show", "HEAD")
		g.compare("show identity", gitIdentityLines, "show")
	})
	t.Run("resolved-conflict", func(t *testing.T) {
		g := newGitOracle(t)
		lines := map[int]string{0: "func alpha(x int) {   ", 14: "func beta_with_a_name_longer_than_forty_bytes(y int) {"}
		with := func(edits map[int]string) []byte {
			all := map[int]string{}
			for k, v := range lines {
				all[k] = v
			}
			for k, v := range edits {
				all[k] = v
			}
			return []byte(numbered(32, all))
		}
		g.publish("base", map[string]string{"code": string(with(nil))})
		g.merge(
			[]scm.Change{{Path: "code", Data: with(map[int]string{8: "  main 8", 25: "  main 25"})}},
			[]scm.Change{{Path: "code", Data: with(map[int]string{8: "  feature 8", 25: "  feature 25", 29: "  feature 29"})}},
			[]scm.Change{{Path: "code", Data: with(map[int]string{8: "  both 8", 20: "  merge 20", 25: "  feature 25", 29: "  feature 29"})}},
		)
		g.compare("combined hunks", gitMergeText, "show", "HEAD")
	})
	t.Run("merge-changes", func(t *testing.T) {
		g := newGitOracle(t)
		g.publish("base", map[string]string{"text": "x\n", "binary": "b\n", "with space": "one\n", "gone": "gone\n"})
		g.merge(
			[]scm.Change{{Path: "text", Data: []byte("x\nz\n")}, {Path: "binary", Data: []byte("b\x00main\n")}, {Path: "with space", Data: []byte("main\n")}},
			[]scm.Change{{Path: "text", Data: []byte("x\ny")}, {Path: "binary", Data: []byte("b\x00feature\n")}, {Path: "with space", Data: []byte("feature\n")}, {Path: "branch", Data: []byte("branch\n")}},
			[]scm.Change{
				{Path: "text", Data: []byte("x\nw")},
				{Path: "binary", Data: []byte("b\x00merge\n")},
				{Path: "with space", Data: []byte("merge\n")},
				{Path: "branch", Data: []byte("changed in merge\n")},
				{Path: "added", Data: []byte("new\n")},
				{Path: "gone", Delete: true},
				{Path: "tool", Data: []byte("run\n"), Mode: 0o755},
			},
		)
		g.compare("combined patches", gitMergeText, "show", "HEAD")
	})
	t.Run("rename", func(t *testing.T) {
		g := newGitOracle(t)
		original := numbered(12, nil)
		changed := numbered(12, map[int]string{3: "  main edit"})
		g.publish("base", map[string]string{"group/item": original})
		g.merge(
			[]scm.Change{{Path: "group/item", Data: []byte(changed)}},
			[]scm.Change{{Path: "group/item", Delete: true}, {Path: "group/moved", Data: []byte(original)}},
			[]scm.Change{{Path: "group/item", Delete: true}, {Path: "group/moved", Data: []byte(changed)}},
		)
		g.compare("renamed in one parent", gitMergeText, "show", "HEAD")
	})
}
