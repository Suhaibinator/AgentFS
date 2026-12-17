package conformance

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
)

func TestLinuxGitSwitchIgnoredFiles(t *testing.T) {
	g := newGitOracle(t)
	g.publish("ignore local files", map[string]string{".gitignore": "cache/\n*.cache\n", "group/.gitignore": "*.local\n"})
	local, virtual := g.head()
	g.branchAt("other", local, virtual)
	g.publish("update tracked file", map[string]string{"anchor": "next\n"})
	g.mkdir("cache/nested")
	files := []string{"root.cache", "cache/nested/data", "group/file.local"}
	for _, name := range files {
		g.write(name, "private "+name+"\n", 0755)
	}
	for _, args := range [][]string{
		{"switch", "other"}, {"checkout", "main"}, {"switch", "-q", "--detach", "other"}, {"checkout", "-q", "main"},
	} {
		want, got := g.local(g.repository, args...), g.command(args...)
		if !want.ok || got != want {
			t.Fatalf("git %q: got %+v, want %+v", args, got, want)
		}
		g.virtual = reopenState(t, g.virtual, map[string]scm.Provider{"memory": g.provider})
		g.compare("status", gitExact, "status", "--short")
		g.compare("tracked file", gitExact, "show", "HEAD:anchor")
		for _, name := range files {
			want, err := os.ReadFile(filepath.Join(g.repository, name))
			if err != nil {
				t.Fatal(err)
			}
			got, err := g.virtual.ReadFile(g.ctx, name)
			if err != nil || string(got) != string(want) {
				t.Fatalf("git %q left %s = %q, %v, want %q", args, name, got, err, want)
			}
			if entry, err := g.virtual.Stat(g.ctx, name); err != nil || entry.Mode.Perm() != 0755 {
				t.Fatalf("git %q left %s mode = %v, %v", args, name, entry.Mode, err)
			}
		}
	}
}
