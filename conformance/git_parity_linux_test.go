package conformance

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
)

// Mounting the repository at / must not add a second slash to the
// repository prefix when Git collapses untracked directory entries.
func TestLinuxGitStatusFromRootMount(t *testing.T) {
	g := newGitOracle(t)
	state := g.virtual.State
	state.Mounts["/"] = state.Mounts["/repo"]
	delete(state.Mounts, "/repo")
	state.Cwd = "/"
	g.mkdir("fresh/sub")
	g.write("fresh/sub/item", "new\n", 0644)
	g.write("group/next", "tracked parent\n", 0644)
	g.write("top", "top level\n", 0644)
	g.compare("root", gitExact, "status", "--short")
	for _, dir := range []string{"fresh", "sub"} {
		g.repository = filepath.Join(g.repository, dir)
		if err := g.virtual.Chdir(g.ctx, dir); err != nil {
			t.Fatal(err)
		}
		g.compare(dir, gitExact, "status", "--short")
		g.compare(dir, gitExact, "status", "--porcelain")
	}
}

func TestLinuxCacheGitStatusAndLog(t *testing.T) {
	for _, script := range []string{
		"mkdir fresh; echo text >fresh/file; cd fresh; git status --short",
		"mkdir -p fresh/sub; echo text >fresh/sub/file; cd fresh/sub; git status -s; git status --porcelain",
		"rm a.txt; mkdir a.txt; cd a.txt; git status --short",
		"git log --oneline -n -1 >/dev/null",
		"git log --oneline -n-5 >/dev/null",
		"git log --oneline --max-count=-2 >/dev/null",
		"git log --oneline -n -1 -n 0",
		"git log -n", "git log --max-count", "git log -n abc", "git log --max-count=2147483648",
		"git log -n --", "git log --max-count --", "git log -n '-1 '", "git log -n -2147483649",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, linuxGit: true, prime: true, script: script})
		})
	}
}

func TestLinuxGitNegativeLocalCount(t *testing.T) {
	g := newGitOracle(t)
	g.write("anchor", "local\n", 0644)
	g.compareExit("stage", "add", "anchor")
	g.compareExit("commit", "commit", "-m", "local")
	for _, args := range [][]string{
		{"-n", "-1"}, {"-n-5"}, {"--max-count=-2"}, {"--max-count", "-2147483648"},
		{"-n", "1", "--max-count=-1"}, {"-n", "-1", "-n", "1"},
		{"-n", " \t-1"}, {"--max-count= -2"}, {"-n-1", "--"}, {"-n", "-0"}, {"-n", " +1"},
	} {
		g.compare("local and published history", gitSubjects, append([]string{"log", "--oneline"}, args...)...)
	}
}

// Git classifies a blob using only its first 8,000 bytes, for both working
// and staged diffs.
func TestLinuxCacheGitBinaryWindow(t *testing.T) {
	for _, n := range []int{7999, 8000, 8030} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, linuxGit: true, prime: true,
				files:  []extraFile{{name: "sample", data: strings.Repeat("a", n) + "\x00\n"}},
				script: "echo edit >>sample; git diff; git add sample; git diff --cached",
			})
		})
	}
}

// Name resolution differs between git show and checkout. Compare warnings
// as well as the selected blobs, including with an unpublished local commit.
func TestLinuxGitRevisionPrecedence(t *testing.T) {
	g := newGitOracle(t)
	first, base := g.head()
	g.publish("second", map[string]string{"anchor": "second\n"})
	second, tip := g.head()
	for _, name := range []string{"other", "abcde", "tags/version", "heads/other", "refs/heads/lone", "refs/tags/lone", "refs/custom/lone"} {
		g.branchAt(name, second, tip)
	}
	for _, name := range []string{
		"main", "other", "tags/release", "refs/tags/nested", "tags/alias",
		"abcde", "version", "heads/literal", "refs/heads/literal", "heads/main", "refs/heads/other",
	} {
		g.tagAt(name, first, base, false)
	}
	g.tagAt("alias", second, tip, false)
	show := func(ref string) {
		t.Helper()
		spec := ref + ":anchor"
		want, got := g.local(g.repository, "show", spec), g.command("show", spec)
		if !want.ok || got != want {
			t.Errorf("git show %s: got %+v, want %+v", spec, got, want)
		}
	}
	for _, ref := range []string{
		"main", "other", "refs/heads/main", "heads/other", "tags/main", "refs/tags/other",
		"tags/release", "refs/tags/nested", "tags/alias", "refs/tags/tags/alias",
		"abcde", "tags/version", "heads/literal", "refs/heads/literal", "heads/main", "refs/heads/other",
		"refs/heads/lone", "refs/tags/lone", "refs/custom/lone", "refs/heads/refs/custom/lone",
	} {
		show(ref)
	}
	for _, ref := range []string{"heads/main", "refs/heads/other", "tags/alias"} {
		want, got := g.local(g.repository, "switch", ref), g.command("switch", ref)
		if want.ok || got != want {
			t.Errorf("git switch %s: got %+v, want %+v", ref, got, want)
		}
	}
	for _, ref := range []string{
		"tags/release", "tags/alias", "refs/tags/nested", "tags/version", "refs/custom/lone",
		"heads/literal", "refs/heads/literal", "heads/main", "heads/other", "refs/heads/other",
	} {
		args := []string{"checkout", "-q", ref}
		g.compareSwitch(ref, args, args)
		g.compareHead(ref)
	}
	g.compareExit("return", "checkout", "-q", "main")
	g.write("anchor", "pending\n", 0644)
	g.compareExit("stage", "add", "anchor")
	g.compareExit("commit", "commit", "-m", "pending")
	for _, ref := range []string{"HEAD", "main", "refs/heads/main", "heads/main", "tags/main"} {
		show(ref)
	}
}

func TestLinuxCacheGitDiffAttributes(t *testing.T) {
	const edits = "echo changed >>a.txt; git diff; git add a.txt; git diff --cached"
	const nonASCII = "echo changed >>é.txt; git diff; git add é.txt; git diff --cached"
	for _, script := range []string{
		"echo 'a.txt -diff' >.gitattributes; " + edits,
		"echo '[z-aa].txt -diff' >.gitattributes; " + edits,
		"echo '[[:digit:]-a].txt -diff' >.gitattributes; " + edits,
		"echo '[!]].txt -diff' >.gitattributes; " + edits,
		"echo 'dir[!x]a.txt -diff' >.gitattributes; cd dir; " + edits,
		"echo '?.txt -diff' >.gitattributes; " + nonASCII,
		"echo '??.txt -diff' >.gitattributes; " + nonASCII,
		"echo 'é.txt -diff' >.gitattributes; " + nonASCII,
		"echo '*.txt binary' >.gitattributes; " + edits,
		`printf '* binary\n[attr]ext -binary\n' >.gitattributes; echo foo >text; git add text; echo changed >>text; git diff`,
		`printf '* binary\n"[attr].txt" diff\n' >.gitattributes; git add .gitattributes; rm .gitattributes; ` + edits,
		`printf '* binary\n/[attr].txt -binary\n' >.gitattributes; ` + edits,
		`printf '* binary\n[attr] -binary\n' >.gitattributes; echo foo >t; git add t; echo changed >>t; git diff`,
		`printf '* binary\n[attr]binary diff\n' >.gitattributes; echo foo >tbinary; git add tbinary; echo changed >>tbinary; git diff`,
		`printf '[attr]binary\n*.txt binary\n' >.gitattributes; ` + edits,
		`printf '[attr]doc -diff\n*.txt doc\n' >.gitattributes; ` + edits,
		`printf '*.txt doc\n[attr]doc -diff\n' >.gitattributes; git add .gitattributes; rm .gitattributes; ` + edits,
		`printf '[attr]doc -diff\n[attr]doc other\n*.txt doc\n' >.gitattributes; ` + edits,
		`printf '[attr]doc -diff\n' >.gitattributes; echo '*.txt doc' >dir/.gitattributes; cd dir; ` + edits,
		`printf '[attr]doc -diff\n*.txt doc\n' >.gitattributes; echo '*.txt !doc' >dir/.gitattributes; cd dir; ` + edits,
		`printf '[attr]doc -diff\n*.txt doc doc=value\n' >.gitattributes; ` + edits,
		`printf '[attr]doc -diff\n*.txt doc -doc\n' >.gitattributes; ` + edits,
		`printf '[attr]doc binary\n*.txt doc -binary\n' >.gitattributes; ` + edits,
		`printf '[attr]a b\n[attr]b -diff a\n*.txt diff a\n' >.gitattributes; ` + edits,
		`printf '[attr]a b\n[attr]b -diff a\n*.txt a diff\n' >.gitattributes; ` + edits,
		`printf '[attr]a b\n[attr]b a\n*.txt a\n' >.gitattributes; ` + edits,
		`printf '[attr]doc diff\nsample doc\n' >.gitattributes; echo changed >>sample; git diff`,
		// Native Git may warn on multiple attribute file reads. Check the
		// effect on the patch here and the diagnostic in the shell tests.
		`printf '* binary\n*.txt -binary # plain\n' >.gitattributes; echo changed >>a.txt; git diff 2>/dev/null`,
		`printf '[attr]doc -diff\n* doc # comment\n' >.gitattributes; echo changed >>a.txt; git diff 2>/dev/null`,
		`printf '[attr]doc -diff bad*\n* doc\n' >.gitattributes; echo changed >>a.txt; git diff 2>/dev/null`,
		`printf '[attr]doc -diff\n* doc\n' >dir/.gitattributes; echo changed >>dir/a.txt; git diff 2>/dev/null`,
		`printf '[attr]doc -diff\n*.txt doc a.b-c_0=v:@#\n' >.gitattributes; ` + edits,
		"echo '* -diff label=Français\u00a0été' >.gitattributes; " + edits,
		"echo '* -diff label=中文\u3000说明' >.gitattributes; " + edits,
		"echo '* -diff\rlabel=plain' >.gitattributes; " + edits,
		"echo '\r*.txt\r-diff' >.gitattributes; " + edits,
		"echo '*.txt binary' >.gitattributes; echo 'a.txt -binary' >>.gitattributes; " + edits,
		"echo '*.txt -diff' >.gitattributes; echo 'a.txt !binary' >>.gitattributes; " + edits,
		"echo '*.txt binary' >.gitattributes; echo '*.txt !binary' >dir/.gitattributes; cd dir; " + edits,
		"echo 'a.txt diff binary -binary' >.gitattributes; " + edits,
		"echo 'a.txt diff binary' >.gitattributes; " + edits,
		"echo 'a.txt binary diff' >.gitattributes; " + edits,
		"echo 'sample diff binary' >.gitattributes; echo 'sample binary=other' >>.gitattributes; echo changed >>sample; git diff",
		"echo '/a.txt diff -diff' >.gitattributes; " + edits,
		"echo '*.txt -diff' >.gitattributes; echo 'a.txt !diff' >>.gitattributes; " + edits,
		"echo 'a.txt -diff' >.gitattributes; git add .gitattributes; rm .gitattributes; " + edits,
		"echo 'a.txt -diff' >.gitattributes; git add .gitattributes; echo 'a.txt diff' >.gitattributes; " + edits,
		"echo '* -diff' >.gitattributes; echo 'a.txt diff' >dir/.gitattributes; cd dir; " + edits,
		"echo '/a.txt -diff' >.gitattributes; cd dir; " + edits,
		"echo '**/a.txt -diff' >.gitattributes; cd dir; " + edits,
		"echo 'dir/***/a.txt -diff' >.gitattributes; cd dir; " + edits,
		"echo 'd** -diff' >.gitattributes; cd dir; " + edits,
		"echo '/d** -diff' >.gitattributes; cd dir; " + edits,
		"echo 'dir/*.txt -diff' >.gitattributes; cd dir; " + edits,
		"echo '* -diff' >.gitattributes; echo 'a.txt diff=other' >>.gitattributes; " + edits,
		"echo '\"two words\" -diff' >.gitattributes; echo changed >>'two words'; git diff",
		"echo 'sample diff' >.gitattributes; echo changed >>sample; git diff",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, linuxGit: true, prime: true, script: script,
				files: []extraFile{{name: "sample", data: "binary\x00\n"}, {name: "é.txt", data: "text\n"}}})
		})
	}
}

func TestLinuxGitShowAttributes(t *testing.T) {
	for _, kind := range []string{"commit", "merge"} {
		t.Run(kind, func(t *testing.T) {
			g := newGitOracle(t)
			if kind == "merge" {
				change := func(text string) []scm.Change {
					return []scm.Change{{Path: "anchor", Data: []byte(text)}}
				}
				g.merge(change("main\n"), change("feature\n"), change("resolved\n"))
			} else {
				g.publish("second", map[string]string{"anchor": "second\n"})
			}
			for _, attr := range []string{"-diff", "diff"} {
				g.write(".gitattributes", "anchor "+attr+"\n", 0644)
				g.compare(attr, func(s string) string {
					_, patch, ok := strings.Cut(s, "\n\ndiff --")
					if !ok {
						t.Fatalf("git show missing patch in %q", s)
					}
					return patch
				}, "show", "HEAD")
			}
		})
	}
}

func TestLinuxCacheGitPatchHeaders(t *testing.T) {
	for _, script := range []string{
		"rm empty; git diff; git add empty; git diff --cached",
		"touch fresh; git add fresh; git diff --cached",
		"printf changed >b.txt; git diff; git add b.txt; git diff --cached",
		"echo changed >>'two words'; git diff",
		"mv a.txt renamed; git add -A; git diff --cached",
		"mv a.txt renamed; echo edit >>renamed; git add -A; git diff --cached",
		"echo 'renamed -diff' >.gitattributes; mv a.txt renamed; echo edit >>renamed; git add a.txt renamed; git diff --cached",
		"echo 'a.txt -diff' >.gitattributes; mv a.txt renamed; echo edit >>renamed; git add a.txt renamed; git diff --cached",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, linuxGit: true, prime: true, script: script})
		})
	}
}

func TestLinuxGitHunkHeadings(t *testing.T) {
	g := newGitOracle(t)
	contents := make(map[string]string)
	for i, heading := range []string{"name", "_name\t  ", "$name\r", "1digit", "école", strings.Repeat("a", 90)} {
		contents[strconv.Itoa(i)] = "intro\n" + heading + "\n" + strings.Repeat(" x\n", 8) + " old\n" + strings.Repeat(" y\n", 8)
	}
	g.publish("headings", contents)
	for name, content := range contents {
		g.write(name, strings.Replace(content, " old", " new", 1)+" end\n", 0755)
	}
	g.chmod("tool", 0755)
	g.compare("working", gitExact, "diff")
	g.compareExit("stage", "add", "-A")
	g.compare("staged", gitExact, "diff", "--cached")
}
