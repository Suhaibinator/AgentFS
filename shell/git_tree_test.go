package shell

import (
	"context"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
)

type gitTreeSource struct {
	scm.Provider
	trees map[string][]scm.TreeEntry
	files map[string]string
	reads []string
}

func (s *gitTreeSource) ListTree(_ context.Context, _, commit, dir string) ([]scm.TreeEntry, error) {
	key := commit + ":" + dir
	s.reads = append(s.reads, key)
	return s.trees[key], nil
}

func (s *gitTreeSource) ReadFile(_ context.Context, _, commit, file string) ([]byte, error) {
	key := commit + ":" + file
	s.reads = append(s.reads, key)
	return []byte(s.files[key]), nil
}

func TestGitTreeDeltasSkipUnchangedObjects(t *testing.T) {
	const dir = fs.ModeDir | 0o755
	source := &gitTreeSource{
		trees: map[string][]scm.TreeEntry{
			"base:": {
				{Name: "vendor", Mode: dir, OID: "unchanged-tree"},
				{Name: "src", Mode: dir, OID: "old-tree"},
				{Name: "script", Mode: 0o644, OID: "script-blob"},
			},
			"tip:": {
				{Name: "script", Mode: 0o755, OID: "script-blob"},
				{Name: "src", Mode: dir, OID: "new-tree"},
				{Name: "vendor", Mode: dir, OID: "unchanged-tree"},
			},
			"base:src": {
				{Name: "keep", Mode: 0o644, OID: "unchanged-blob"},
				{Name: "edit", Mode: 0o644},
				{Name: "old", Mode: 0o644, OID: "moved-blob"},
			},
			"tip:src": {
				{Name: "keep", Mode: 0o644, OID: "unchanged-blob"},
				{Name: "edit", Mode: 0o644},
				{Name: "new", Mode: 0o644, OID: "moved-blob"},
			},
		},
		files: map[string]string{
			"base:script": "run\n", "tip:script": "run\n",
			"base:src/edit": "before\n", "tip:src/edit": "after\n",
			"base:src/old": "same\n", "tip:src/new": "same\n",
		},
	}
	repo := gitRepo{provider: source, call: &Call{}}
	var deltas []gitDelta
	if err := repo.treeDeltas(t.Context(), "base", "tip", "", &deltas); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"base:", "tip:", "base:script", "tip:script", "base:src", "tip:src",
		"base:src/edit", "tip:src/edit", "tip:src/new", "base:src/old",
	}
	if !slices.Equal(source.reads, want) {
		t.Fatalf("reads = %v, want %v", source.reads, want)
	}
	var patch strings.Builder
	if err := repo.printPatches(t.Context(), &patch, deltas); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"old mode 100644\nnew mode 100755", "-before\n+after\n", "rename from src/old\nrename to src/new"} {
		if !strings.Contains(patch.String(), part) {
			t.Errorf("patch %q is missing %q", patch.String(), part)
		}
	}
}
