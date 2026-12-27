package shell

import (
	"io/fs"
	"testing"
)

func TestIgnoreRulesExtend(t *testing.T) {
	// A child with its own rules must not append into the parent's spare
	// capacity, where another child could overwrite its rules.
	parent := make([]ignoreRule, 2)
	copy(parent, parseIgnoreFile("/", "*.log", false, nil))
	rules := ignoreRules{"/": parent[:1]}
	rules.extend("/a", nil)
	rules.extend("/b", []ignoreRule{})
	for _, dir := range []string{"/a", "/b"} {
		if got := rules[dir]; len(got) != 1 || &got[0] != &parent[0] {
			t.Errorf("%s did not reuse the parent's rules", dir)
		}
	}

	rules.extend("/a/first", parseIgnoreFile("/a/first", "!keep.log", false, nil))
	rules.extend("/a/second", parseIgnoreFile("/a/second", "!other.log", false, nil))
	if parent[1] != (ignoreRule{}) {
		t.Error("child changed the parent's backing array")
	}
	for name, want := range map[string]bool{
		"/keep.log":           true,
		"/a/keep.log":         true,
		"/a/first/keep.log":   false,
		"/a/first/other.log":  true,
		"/a/second/keep.log":  true,
		"/a/second/other.log": false,
		"/b/keep.log":         true,
	} {
		if got := rules.excludes(name, false); got != want {
			t.Errorf("excludes(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestIgnoreRulesReplaceRoot(t *testing.T) {
	rules := make(ignoreRules)
	rules.extend("/", parseIgnoreFile("/", "*.log", false, nil))
	own := parseIgnoreFile("/", "*.tmp", false, nil)
	rules.extend("/", own)
	own[0].negate = true
	if rules.excludes("/old.log", false) || !rules.excludes("/new.tmp", false) {
		t.Error("root should contain only a copy of its latest rules")
	}
	rules.extend("/", nil)
	if got, ok := rules["/"]; !ok || got != nil {
		t.Errorf("cleared root = %v, present = %v, want nil and present", got, ok)
	}
}

func TestGitIgnoresCacheSuccessfulLoadsOnly(t *testing.T) {
	ctx := t.Context()
	ws, _, _ := gitFixture(t)
	g := gitRepo{call: &Call{FS: ws}, root: "/project"}.ignores()
	if err := ws.WriteLink(ctx, "dir/.gitignore", []byte("bad"), fs.ModeSymlink|0777); err != nil {
		t.Fatal(err)
	}
	if err := g.load(ctx, "/project/dir"); err == nil {
		t.Fatal("loading symlinked .gitignore succeeded")
	}
	if got, ok := g.rules["/project"]; !ok || got != nil {
		t.Fatalf("parent with no .gitignore = %v, present = %v, want nil and present", got, ok)
	}
	// The parent should stay cached even though its rule slice is nil.
	if err := ws.WriteLink(ctx, ".gitignore", []byte("bad"), fs.ModeSymlink|0777); err != nil {
		t.Fatal(err)
	}
	if err := ws.Remove(ctx, "dir/.gitignore", false); err != nil {
		t.Fatal(err)
	}
	if err := ws.WriteFile(ctx, "dir/.gitignore", []byte("*.log\n")); err != nil {
		t.Fatal(err)
	}
	if ignored, err := g.ignored(ctx, "/project/dir/debug.log"); err != nil || !ignored {
		t.Errorf("retry after fixing .gitignore: ignored = %v, error = %v", ignored, err)
	}
}
