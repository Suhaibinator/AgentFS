//go:build darwin || linux

package conformance

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
)

// publish commits files on main on both sides and advances the clean
// virtual mount to the new commit.
func (g *gitOracle) publish(message string, files map[string]string) {
	g.t.Helper()
	var changes []scm.Change
	for name, content := range files {
		p := filepath.Join(g.repository, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			g.t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			g.t.Fatal(err)
		}
		changes = append(changes, scm.Change{Path: name, Data: []byte(content)})
	}
	g.require(g.local(g.repository, "add", "-A"))
	g.require(g.local(g.repository, "commit", "-m", message))
	g.require(g.local(g.repository, "push", "origin", "main"))
	mount := g.virtual.State.Mounts["/repo"]
	id, err := g.provider.Publish(g.ctx, "repo", "main", mount.Commit, changes, message)
	if err != nil {
		g.t.Fatal(err)
	}
	mount.Commit = id
	g.virtual.State.Mounts["/repo"] = mount
}

// head returns the local and virtual commit IDs of HEAD.
func (g *gitOracle) head() (local, virtual string) {
	g.t.Helper()
	return strings.TrimSpace(g.require(g.local(g.repository, "rev-parse", "HEAD"))), g.virtual.State.Mounts["/repo"].Commit
}

// tagAt creates a tag on both sides. An annotated local tag is a tag
// object; the in-memory provider stores the commit it peels to.
func (g *gitOracle) tagAt(name, local, virtual string, annotated bool) {
	g.t.Helper()
	args := []string{"tag", name, local}
	if annotated {
		args = []string{"tag", "-a", "-m", "Release " + name, name, local}
	}
	g.require(g.local(g.repository, args...))
	if err := g.provider.CreateTag("repo", name, virtual); err != nil {
		g.t.Fatal(err)
	}
}

// branchAt creates a published branch on both sides, tracked locally.
func (g *gitOracle) branchAt(name, local, virtual string) {
	g.t.Helper()
	g.require(g.local(g.repository, "branch", name, local))
	g.require(g.local(g.repository, "push", "-u", "origin", "refs/heads/"+name+":refs/heads/"+name))
	if err := g.provider.CreateBranch("repo", name, virtual); err != nil {
		g.t.Fatal(err)
	}
}

var gitFeedbackHash = regexp.MustCompile(`(?i)\b[0-9a-f]{7,64}\b`)

// gitFeedback keeps the checkout feedback lines that AgentFS reproduces and
// the first line of an error, with object names normalized. The
// detached-HEAD advice paragraph is tailored to the workspace.
func gitFeedback(s string) string {
	var lines []string
	for i, line := range strings.Split(strings.TrimSuffix(s, "\n"), "\n") {
		keep := i == 0 && (strings.HasPrefix(line, "fatal: ") || strings.HasPrefix(line, "error: "))
		for _, prefix := range []string{"warning: refname", "Note: switching to", "HEAD is now at", "Previous HEAD position was", "Switched to branch", "Already on", "hint: If you want to detach"} {
			keep = keep || strings.HasPrefix(line, prefix)
		}
		if !keep {
			continue
		}
		// AgentFS appends its own suggestion to git's pathspec error.
		if cut := strings.Index(line, " known to git"); cut >= 0 {
			line = line[:cut+len(" known to git")]
		}
		lines = append(lines, gitFeedbackHash.ReplaceAllString(line, "HASH"))
	}
	return strings.Join(lines, "\n")
}

// compareSwitch runs a checkout with arguments for each side, such as
// commit IDs, and compares the exit status, standard output and feedback.
func (g *gitOracle) compareSwitch(label string, local, virtual []string) {
	g.t.Helper()
	want, got := g.local(g.repository, local...), g.command(virtual...)
	if want.code != got.code || gitHashes(want.output) != gitHashes(got.output) || gitFeedback(want.diagnostics) != gitFeedback(got.diagnostics) {
		g.t.Errorf("%s: git %q\nvirtual (exit %d): %q\n%s\nlocal %q (exit %d): %q\n%s", label, virtual, got.code, got.output, got.diagnostics, local, want.code, want.output, want.diagnostics)
	}
}

func (g *gitOracle) compareHead(label string) {
	g.t.Helper()
	g.compare(label+": status", gitHashes, "status")
	g.compare(label+": short status", gitExact, "status", "--short")
	g.compare(label+": branch", gitHashes, "branch")
	g.compare(label+": branch --list", gitHashes, "branch", "--list")
	g.compare(label+": committed file", gitExact, "show", "HEAD:anchor")
	g.compare(label+": history", gitSubjects, "log", "--oneline")
}

var gitListingTags = strings.Fields("@ V0.9 origin/t release/2024 v1.0 v1.1 v1.10 v1.2 v10.0 v2.0 v2.0-rc1")

func TestVirtualGitTagListing(t *testing.T) {
	g := newGitOracle(t)
	local, virtual := g.head()
	for _, name := range gitListingTags {
		g.tagAt(name, local, virtual, name == "v1.1" || name == "v2.0")
	}
	for _, args := range [][]string{
		{"tag"}, {"tag", "-l"}, {"tag", "--list"}, {"tag", "--sort=refname"}, {"tag", "--no-sort"},
		{"tag", "-l", "v1.*"}, {"tag", "-l", "v1.*", "rel*"}, {"tag", "--list", "rel*"},
		{"tag", "-l", "*2024"}, {"tag", "-l", "*/*"}, {"tag", "-l", "release"}, {"tag", "-l", ""},
		{"tag", "-l", "v1.[0"}, {"tag", "-l", `v1.0\`}, {"tag", "-l", "v0.9"}, {"tag", "-l", "refs/tags/v1.0"},
		{"tag", "-l", "nomatch"}, {"tag", "-l", "[vV]1.[01]"}, {"tag", "-l", "v[!1]*"}, {"tag", "-l", "v[^1]*"},
		{"tag", "-l", "[[:upper:]]*"}, {"tag", "-l", `\v1.0`}, {"tag", "-l", "v?.?"}, {"tag", "-l", "--", "v2*"},
		{"tag", "--sort=v:refname"}, {"tag", "--sort=version:refname"}, {"tag", "--sort=-v:refname"},
		{"tag", "--sort", "-v:refname"}, {"tag", "--sort=-refname"}, {"tag", "--sort=-v:refname", "--sort=refname"},
		{"tag", "-l", "--sort=v:refname", "v1.*"},
	} {
		g.compare("tag listing", gitExact, args...)
	}
	// Creating, deleting and filtering forms are refused in the workspace.
	for _, args := range [][]string{
		{"tag", "v3.0"}, {"tag", "v1.*"}, {"tag", "-d", "v1.0"}, {"tag", "-a", "-m", "x", "v3.0"},
		{"tag", "-n"}, {"tag", "--contains", "HEAD"}, {"tag", "--sort=-creatordate"},
	} {
		if result := g.command(args...); result.ok || result.output != "" {
			t.Errorf("virtual git %q succeeded: %q", args, result.output)
		}
	}
	tags, err := g.provider.Tags(g.ctx, "repo")
	if err != nil || len(tags) != len(gitListingTags) {
		t.Fatalf("refused commands changed tags: %v, %v", tags, err)
	}
}

// gitAwkwardTagNames exercise git's version sort.
var gitAwkwardTagNames = strings.Fields(`0 00 000 001 00a 01 0a 1 1.0 1.0a 9 10 2024-01-02 2024-01-10
2024-1-2 V1 a a000 a009 a0090 a00 a00a a01 a010 a09 a0 a0a a1 a1.0001 a1.000 a1.001 a1.00 a1.01 a1.0
a1.1 a1a a2 a10 release-1 release/9 release/2024 release/2024.1 v001 v00 v01 v0 v0.001 v0.01 v0.010
v0.09 v0.0.9 v0.0.10 v0.1 v1.00 v1.01 v1.010 v1.0 v1.0+build v1.0-rc1 v1.0-rc2 v1.0-rc10 v1.0.0
v1.0.0.0 v1.0.1 v1.1 v1.9 v1.10 v1a v2 v2.00 v2.0 v2.0-beta v2.0.0 v2.0_1 v9 v10 x01y2 x1y002 x1y02
x1y1 x1y2 x1y10`)

func TestVirtualGitTagVersionOrder(t *testing.T) {
	g := newGitOracle(t)
	local, virtual := g.head()
	names := slices.Clone(gitAwkwardTagNames)
	for _, name := range names {
		g.tagAt(name, local, virtual, false)
	}
	for _, args := range [][]string{
		{"tag"}, {"tag", "--sort=v:refname"}, {"tag", "--sort=-v:refname"}, {"tag", "-l", "--sort=v:refname", "a*"},
		{"tag", "-l", "--sort=-version:refname", "v[0-9]*", "x*"},
	} {
		g.compare("version order", gitExact, args...)
	}
}

func TestVirtualGitDetachedCheckout(t *testing.T) {
	g := newGitOracle(t)
	firstLocal, firstVirtual := g.head()
	g.tagAt("v1.0", firstLocal, firstVirtual, false)
	g.publish("Second commit", map[string]string{"anchor": "second\n", "later/file": "later\n"})
	secondLocal, secondVirtual := g.head()
	g.tagAt("v1.1", secondLocal, secondVirtual, true)
	g.branchAt("other", firstLocal, firstVirtual)
	g.tagAt("origin/t", firstLocal, firstVirtual, false)
	g.tagAt("@", secondLocal, secondVirtual, false)
	same := func(label string, args ...string) {
		t.Helper()
		g.compareSwitch(label, args, args)
	}
	each := func(label string, args []string, local, virtual string) {
		t.Helper()
		g.compareSwitch(label, append(slices.Clone(args), local), append(slices.Clone(args), virtual))
	}

	same("lightweight tag", "checkout", "v1.0")
	g.snapshot()
	g.compareHead("lightweight tag")
	same("annotated tag while detached", "checkout", "v1.1")
	g.compareHead("annotated tag")
	same("detaching at the same commit keeps the label", "checkout", "--detach")
	g.compareHead("same commit")
	same("tags/ prefix", "checkout", "tags/v1.0")
	g.compareHead("tags/ prefix")
	same("refs/tags/ prefix", "checkout", "refs/tags/v1.1")
	g.compareHead("refs/tags/ prefix")
	same("return to the branch", "checkout", "main")
	g.snapshot()
	g.compareHead("returned")
	same("already on the branch", "checkout", "main")
	same("HEAD on a branch", "checkout", "HEAD")
	same("no ref on a branch", "checkout")
	same("switch to the current branch", "switch", "main")
	same("switch -- branch", "switch", "--", "main")
	same("checkout --", "checkout", "--")
	same("switch HEAD on a branch", "switch", "HEAD")
	same("empty ref on a branch", "checkout", "")
	same("empty ref with --detach on a branch", "checkout", "--detach", "")
	same("switch to an empty ref on a branch", "switch", "")
	g.compareHead("empty refs on a branch")

	each("full commit ID", []string{"checkout"}, firstLocal, firstVirtual)
	g.compareHead("full commit ID")
	same("HEAD while detached", "checkout", "HEAD")
	same("switch HEAD while detached", "switch", "HEAD")
	// An empty ref is not the missing branch of a detached HEAD.
	same("empty ref while detached", "checkout", "")
	same("quiet empty ref while detached", "checkout", "-q", "")
	same("empty ref with --detach while detached", "checkout", "--detach", "")
	same("empty ref before -- while detached", "checkout", "", "--")
	same("switch to an empty ref while detached", "switch", "")
	same("switch --detach to an empty ref while detached", "switch", "--detach", "")
	g.compareHead("empty refs while detached")
	same("detach at a branch", "checkout", "--detach", "main")
	g.compareHead("detached at a branch")
	same("switch back", "switch", "main")
	each("upper-case commit ID", []string{"checkout"}, strings.ToUpper(secondLocal), strings.ToUpper(secondVirtual))
	g.compareHead("upper-case commit ID")
	same("switch -d tag", "switch", "-d", "v1.0")
	g.compareHead("switch -d")
	each("abbreviated commit ID", []string{"switch", "--detach"}, secondLocal[:7], secondVirtual[:7])
	g.compareHead("abbreviated commit ID")
	same("detach without a ref", "checkout", "--detach")
	same("switch to another branch", "switch", "other")
	g.compareHead("other branch")
	same("quiet detach", "checkout", "-q", "v1.1")
	g.compareHead("quiet detach")
	same("quiet return", "checkout", "--quiet", "main")
	same("switch --detach without a ref", "switch", "--detach")
	g.compareHead("switch --detach")
	same("ref followed by --", "checkout", "v1.0", "--")
	g.compareHead("ref followed by --")
	same("detach at another branch", "checkout", "--detach", "other")
	g.compareHead("detached at another branch")
	same("heads/ prefix", "checkout", "heads/main")
	g.compareHead("heads/ prefix")
	same("refs/heads/ prefix", "checkout", "refs/heads/other")
	g.compareHead("refs/heads/ prefix")
	same("back to main", "checkout", "main")
	g.compareHead("back to main")
	same("tag named like a remote branch", "checkout", "origin/t")
	g.compareHead("tag named like a remote branch")
	same("tag named @", "checkout", "tags/@")
	g.compareHead("tag named @")
	same("main again", "checkout", "main")

	// Errors leave HEAD where it is.
	same("unknown ref", "checkout", "nosuch")
	same("unknown ref with --detach", "checkout", "--detach", "nosuch")
	same("unknown ref before --", "checkout", "nosuch", "--")
	same("unknown tag", "checkout", "tags/nosuch")
	same("switch to a tag", "switch", "v1.0")
	same("switch to a tags/ tag", "switch", "tags/v1.0")
	same("switch to a refs/tags/ tag", "switch", "refs/tags/v1.1")
	same("switch to an unknown ref", "switch", "nosuch")
	same("switch --detach to an unknown ref", "switch", "--detach", "nosuch")
	same("switch without a ref", "switch")
	each("switch to a commit", []string{"switch"}, firstLocal[:7], firstVirtual[:7])
	same("switch to a qualified branch", "switch", "refs/heads/other")
	if local, virtual := g.local(g.repository, "checkout", firstLocal[:3]), g.command("checkout", firstVirtual[:3]); local.code != 1 || virtual.code != 1 {
		t.Errorf("three-digit commit prefix: local exit %d, virtual exit %d", local.code, virtual.code)
	}
	g.compareHead("after errors")
}

func TestVirtualGitAmbiguousRefAndGuards(t *testing.T) {
	g := newGitOracle(t)
	firstLocal, firstVirtual := g.head()
	g.publish("Second commit", map[string]string{"anchor": "second\n"})
	secondLocal, secondVirtual := g.head()
	g.branchAt("dup", firstLocal, firstVirtual)
	g.tagAt("dup", secondLocal, secondVirtual, false)
	g.tagAt("v1.0", firstLocal, firstVirtual, true)

	// A branch wins over a tag with the same name, with a warning.
	g.compareSwitch("ambiguous name", []string{"checkout", "dup"}, []string{"checkout", "dup"})
	g.compareHead("ambiguous name")
	g.compareSwitch("return before quiet", []string{"checkout", "main"}, []string{"checkout", "main"})
	g.compareSwitch("quiet ambiguous name", []string{"checkout", "-q", "dup"}, []string{"checkout", "-q", "dup"})
	g.compareSwitch("switch away", []string{"switch", "main"}, []string{"switch", "main"})
	g.compareSwitch("switch to an ambiguous name", []string{"switch", "dup"}, []string{"switch", "dup"})
	g.compareSwitch("leave the ambiguous branch", []string{"switch", "main"}, []string{"switch", "main"})
	// Git cannot name an ambiguous ref, so status shows the commit.
	g.compareSwitch("detach at an ambiguous name", []string{"checkout", "--detach", "dup"}, []string{"checkout", "--detach", "dup"})
	g.compareHead("detached at an ambiguous name")
	g.compareSwitch("switch --detach at an ambiguous name", []string{"switch", "--detach", "dup"}, []string{"switch", "--detach", "dup"})
	g.compareHead("switch --detach at an ambiguous name")
	g.compareSwitch("detach at the qualified branch", []string{"checkout", "--detach", "heads/dup"}, []string{"checkout", "--detach", "heads/dup"})
	g.compareHead("detached at the qualified branch")
	g.compareSwitch("back to main", []string{"checkout", "main"}, []string{"checkout", "main"})
	g.compareSwitch("qualified tag", []string{"checkout", "tags/dup"}, []string{"checkout", "tags/dup"})
	g.compareHead("qualified tag")
	g.compareSwitch("return", []string{"checkout", "main"}, []string{"checkout", "main"})

	g.compareSwitch("detach for guards", []string{"checkout", "v1.0"}, []string{"checkout", "v1.0"})
	g.write("anchor", "dirty\n", 0o644)
	// The diagnostics differ, so compare the outcome.
	g.compareExit("a working change blocks leaving", "checkout", "main")
	g.compareExit("stage while detached", "add", "anchor")
	g.compare("staged while detached", gitExact, "status", "--short")
	g.compare("staged diff while detached", gitPatchText, "diff", "--cached")
	g.compareExit("a staged change blocks leaving", "switch", "main")
	g.compareHead("blocked")
	// Git can commit on a detached HEAD, but the workspace cannot publish it.
	if result := g.command("commit", "-m", "detached"); result.ok || !strings.Contains(result.diagnostics, "cannot commit: HEAD is detached at v1.0") {
		t.Errorf("detached commit: %+v", result)
	}
	if len(g.virtual.State.Pending["/repo"]) != 0 {
		t.Error("detached commit saved a local commit")
	}
	g.write("anchor", "initial\n", 0o644)
	g.compareExit("restore the staged file", "add", "anchor")
	g.compare("clean again", gitExact, "status", "--short")
	g.compareSwitch("leave the clean detached HEAD", []string{"switch", "main"}, []string{"switch", "main"})
	g.compareHead("left")
}
