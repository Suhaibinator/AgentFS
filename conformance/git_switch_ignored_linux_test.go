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

func TestLinuxGitSwitchKeepsWorkingDirectoryParents(t *testing.T) {
	for _, tc := range []struct{ command, parent, existing, edit string }{
		{"switch", "new", "/repo", "rm -r sub"},
		{"checkout", "group/new/middle", "/repo/group", "mv sub ../../saved"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			g := newGitOracle(t)
			local, virtual := g.head()
			g.branchAt("other", local, virtual)
			g.publish("add tracked file", map[string]string{tc.parent + "/sub/file": "tracked\n"})

			// Removing the last child must leave its parent usable, even
			// after saving the session with the now-empty directory as cwd.
			script := "cd " + tc.parent + "/sub && git " + tc.command + " -q other && cd .. && " + tc.edit
			cmd := oracleCommand(t, g.ctx, g.sandbox, "/bin/bash", "-c", script, "bash")
			cmd.Dir, cmd.Env = g.repository, g.env
			boundOracleProcess(cmd)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("native %q: %v, %s", script, err, out)
			}
			g.shell(script)
			g.virtual = reopenState(t, g.virtual, map[string]scm.Provider{"memory": g.provider})
			g.repository = filepath.Join(g.repository, tc.parent)
			if got := g.virtual.State.Cwd; got != "/repo/"+tc.parent {
				t.Fatalf("restored working directory = %q", got)
			}
			if entry, err := g.virtual.Stat(g.ctx, "."); err != nil || !entry.Mode.IsDir() {
				t.Fatalf("restored directory = %v, %v", entry, err)
			}
			for dir := g.virtual.State.Cwd; dir != tc.existing; dir = filepath.Dir(dir) {
				if _, ok := g.virtual.State.Overlay[dir]; !ok {
					t.Fatalf("switch left directory %q implicit", dir)
				}
			}
			if _, ok := g.virtual.State.Overlay[tc.existing]; ok {
				t.Fatalf("switch covered existing directory %q", tc.existing)
			}
			g.write("note", "saved\n", 0644)
			g.compare("relative write", gitExact, "status", "--short")
		})
	}
}
