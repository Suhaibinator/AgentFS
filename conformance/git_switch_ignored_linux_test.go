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

func TestLinuxGitSwitchKeepsWorkingDirectory(t *testing.T) {
	g := newGitOracle(t)
	local, virtual := g.head()
	g.branchAt("other", local, virtual)
	g.publish("add tracked file", map[string]string{"new/sub/item": "tracked\n"})
	g.repository = filepath.Join(g.repository, "new", "sub")
	if err := g.virtual.Chdir(g.ctx, "new/sub"); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"switch", "checkout"} {
		args := []string{cmd, "other"}
		g.compareSwitch(cmd, args, args)
		g.virtual = reopenState(t, g.virtual, map[string]scm.Provider{"memory": g.provider})
		if got := g.virtual.State.Cwd; got != "/repo/new/sub" {
			t.Fatalf("restored working directory = %q", got)
		}
		if entries, err := os.ReadDir(g.repository); err != nil || len(entries) != 0 {
			t.Fatalf("Git working directory = %v, %v", entries, err)
		}
		if entries, err := g.virtual.ReadDir(g.ctx, "."); err != nil || len(entries) != 0 {
			t.Fatalf("restored working directory entries = %v, %v", entries, err)
		}
		g.compare("empty", gitExact, "status", "--short")
		g.write("private", "data\n", 0644)
		g.compare("new relative file", gitExact, "status", "--short")
		g.remove("private")
		args = []string{cmd, "main"}
		g.compareSwitch(cmd, args, args)
		if data, err := g.virtual.ReadFile(g.ctx, "item"); err != nil || string(data) != "tracked\n" {
			t.Fatalf("restored tracked file = %q, %v", data, err)
		}
	}
}
