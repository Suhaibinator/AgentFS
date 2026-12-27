package shell

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

// Count logical reads, including cache hits. Forward optional lookups so
// the counter never forces a directory copy. A local interface also lets
// this benchmark run on versions predating single-entry object IDs.
type benchmarkTreeLookup interface {
	LookupTreeEntry(context.Context, string, string, string, string) (scm.TreeEntry, bool, error)
}

type switchReadCounter struct {
	scm.Provider
	scm.TreeLister
	scm.EntryLookup
	benchmarkTreeLookup
	reads int
}

func (p *switchReadCounter) ReadFile(ctx context.Context, repo, commit, name string) ([]byte, error) {
	p.reads++
	return p.Provider.ReadFile(ctx, repo, commit, name)
}

func BenchmarkGitSwitchOpenFile(b *testing.B) {
	for _, tc := range []struct {
		name        string
		size, width int
		changed     bool
	}{
		{"Unchanged1MiB", 1 << 20, 1, false},
		{"Changed1MiB", 1 << 20, 1, true},
		{"UnchangedWide", 64, 4096, false},
		{"ChangedWide", 64, 4096, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			ctx := b.Context()
			source := &gitTreeSource{trees: make(map[string][]scm.TreeEntry), files: make(map[string]string)}
			cache := scm.NewCache(source, 8<<20, func(context.Context, string) error { return nil })
			for _, ref := range []string{"old", "new"} {
				tree := make([]scm.TreeEntry, tc.width)
				for i := range tree[:tc.width-1] {
					tree[i] = scm.TreeEntry{Name: fmt.Sprintf("a%04d", i), Mode: 0o644, OID: "sibling"}
				}
				data, id := strings.Repeat("a", tc.size), "same"
				if tc.changed && ref == "new" {
					data, id = data[:len(data)-1]+"b", "changed"
				}
				tree[tc.width-1] = scm.TreeEntry{Name: "file", Mode: 0o644, OID: id}
				source.trees[ref+":"], source.files[ref+":file"] = tree, data
				if _, err := cache.ReadDir(ctx, "repo", ref, ""); err != nil {
					b.Fatal(err)
				}
				if _, err := cache.ReadFile(ctx, "repo", ref, "file"); err != nil {
					b.Fatal(err)
				}
			}
			lookup, _ := cache.(benchmarkTreeLookup)
			p := &switchReadCounter{
				Provider: cache, TreeLister: cache.(scm.TreeLister),
				EntryLookup: cache.(scm.EntryLookup), benchmarkTreeLookup: lookup,
			}
			state := vfs.NewState()
			state.Cwd = "/repo"
			mount := vfs.Mount{Provider: "git", Repository: "repo", Commit: "old", Branch: "main"}
			state.Mounts[state.Cwd] = mount
			w, err := vfs.Open(state, map[string]scm.Provider{"git": p})
			if err != nil {
				b.Fatal(err)
			}
			const name = "/repo/file"
			file := &redirectFile{path: name}
			files := openFiles{name: file}
			call := &Call{FS: w, shell: &runner{files: files}}
			r := gitRepo{call: call, root: state.Cwd, mount: mount, provider: p}
			next := mount
			next.Commit, next.Branch = "new", "other"
			b.ReportAllocs()
			for b.Loop() {
				// Reopen a changed file before the next switch.
				file.path, files[name] = name, file
				if err := r.switchMount(ctx, next, gitKeepIgnored, nil); err != nil {
					b.Fatal(err)
				}
				r.mount, next = next, r.mount
			}
			if (file.path == "") != tc.changed || len(source.reads) != 4 {
				b.Fatalf("descriptor %q, backend reads %v", file.path, source.reads)
			}
			b.ReportMetric(float64(p.reads)/float64(b.N), "blob-reads/op")
		})
	}
}
