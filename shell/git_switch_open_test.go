package shell

import (
	"context"
	"errors"
	"io/fs"
	"reflect"
	"slices"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

type switchTreeSource struct {
	scm.Provider
	ids   map[string]string
	reads []string
	fail  string
}

func (s *switchTreeSource) ListTree(ctx context.Context, repo, commit, dir string) ([]scm.TreeEntry, error) {
	key := commit + ":" + dir
	s.reads = append(s.reads, key)
	if key == s.fail {
		return nil, fs.ErrPermission
	}
	tree, err := scm.ListTree(ctx, s.Provider, repo, commit, dir)
	for i, e := range tree {
		if dir == "dir" && e.Name == "file.txt" {
			tree[i].OID = s.ids[commit]
		}
	}
	return tree, err
}

func (s *switchTreeSource) ReadFile(ctx context.Context, repo, commit, name string) ([]byte, error) {
	key := commit + ":" + name
	s.reads = append(s.reads, key)
	if key == s.fail {
		return nil, fs.ErrPermission
	}
	return s.Provider.ReadFile(ctx, repo, commit, name)
}

func TestGitSwitchOpenFileIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, oldID, newID, data string
		mode                     fs.FileMode
		skipBlobs, attached      bool
	}{
		{"unchanged", "same", "same", "old\n", 0o644, true, true},
		{"opaque IDs", "a", "b", "old\n", 0o644, false, true},
		{"unknown IDs", "", "", "old\n", 0o644, false, true},
		{"unknown target", "a", "", "old\n", 0o644, false, true},
		{"changed", "a", "b", "new\n", 0o644, false, false},
		{"executable", "same", "same", "old\n", 0o755, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, remote, old := gitFixture(t)
			change := scm.Change{Path: "dir/file.txt", Data: []byte(tc.data), Mode: tc.mode}
			next, err := remote.Publish(t.Context(), "project", "other", old, []scm.Change{change, {Path: "sibling"}}, "target")
			if err != nil {
				t.Fatal(err)
			}
			source := &switchTreeSource{Provider: remote, ids: map[string]string{old: tc.oldID, next: tc.newID}}
			w, err = vfs.Open(w.State, map[string]scm.Provider{"memory": source})
			if err != nil {
				t.Fatal(err)
			}
			status, out, diag := runScript(t, w, "{ git switch -q other && echo after; } >>dir/file.txt")
			if status != 0 || out != "" || diag != "" || w.State.Mounts["/project"].Commit != next {
				t.Fatalf("switch returned %d, stdout %q, stderr %q, mount %+v", status, out, diag, w.State.Mounts["/project"])
			}
			reads := []string{old + ":dir", next + ":dir"}
			if !tc.skipBlobs {
				reads = append(reads, old+":dir/file.txt", next+":dir/file.txt")
			}
			want := tc.data
			if tc.attached {
				// Only the append itself needs to read the unchanged file.
				reads = append(reads, next+":dir/file.txt")
				want += "after\n"
			}
			if !slices.Equal(source.reads, reads) {
				t.Errorf("reads = %q, want %q", source.reads, reads)
			}
			if got, err := w.ReadFile(t.Context(), "dir/file.txt"); err != nil || string(got) != want {
				t.Errorf("after append = %q, %v, want %q", got, err, want)
			}
		})
	}
}

func TestGitCheckoutUnchangedOpenFileSkipsBodies(t *testing.T) {
	f := newSwitchFixture(t)
	source := &switchTreeSource{Provider: f.provider, ids: map[string]string{f.tip: "same", f.base: "same"}}
	w, err := vfs.Open(f.fs.State, map[string]scm.Provider{"memory": source})
	if err != nil {
		t.Fatal(err)
	}
	status, out, diag := runScript(t, w, "git checkout -q v1.0 >>dir/file.txt")
	if status != 0 || out != "" || diag != "" || f.mount().Commit != f.base {
		t.Fatalf("checkout returned %d, stdout %q, stderr %q, mount %+v", status, out, diag, f.mount())
	}
	if want := []string{f.tip + ":dir", f.base + ":dir"}; !slices.Equal(source.reads, want) {
		t.Fatalf("reads = %q, want %q", source.reads, want)
	}
}

func TestGitSwitchOpenFileReadFailureIsAtomic(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		target     bool
	}{
		{"old tree", "dir", false},
		{"target tree", "dir", true},
		{"old blob", "dir/file.txt", false},
		{"target blob", "dir/file.txt", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSwitchFixture(t)
			commit := f.tip
			if tc.target {
				commit = f.base
			}
			source := &switchTreeSource{
				Provider: f.provider, ids: map[string]string{f.tip: "old", f.base: "new"},
				fail: commit + ":" + tc.path,
			}
			w, err := vfs.Open(f.fs.State, map[string]scm.Provider{"memory": source})
			if err != nil {
				t.Fatal(err)
			}
			before := w.State.Clone()
			const name = "/project/dir/file.txt"
			file := &redirectFile{path: name}
			files := openFiles{name: file}
			call := &Call{FS: w, shell: &runner{files: files}}
			r := gitRepo{call: call, root: "/project", mount: f.mount(), provider: source}
			next := r.mount
			next.Branch, next.Commit = "other", f.base
			err = r.switchMount(t.Context(), next, gitKeepIgnored, nil)
			if !errors.Is(err, fs.ErrPermission) || !reflect.DeepEqual(before, w.State) || file.path != name || files[name] != file {
				t.Fatalf("failed checkout: err %v, mount %+v, descriptor %q", err, f.mount(), file.path)
			}
		})
	}
}
