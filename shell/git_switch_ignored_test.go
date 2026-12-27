package shell

import (
	"bytes"
	"io"
	"io/fs"
	"reflect"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
)

const ignoredFile = "cache/nested/data"

func ignoredSwitchFixture(t *testing.T, target ...scm.Change) *switchFixture {
	t.Helper()
	f := newSwitchFixture(t)
	rules := []scm.Change{{Path: ".gitignore", Data: []byte("cache/\n*.local\n!visible.local\nfile.txt\n")}}
	id, err := f.provider.Publish(f.ctx, "project", "main", f.tip, rules, "Ignore local files")
	if err != nil {
		t.Fatal(err)
	}
	m := f.mount()
	m.Commit = id
	f.fs.State.Mounts["/project"] = m
	if err := f.provider.CreateBranch("project", "target", id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.provider.Publish(f.ctx, "project", "target", id, target, "New branch"); err != nil {
		t.Fatal(err)
	}
	if err := f.fs.Mkdir(f.ctx, "cache/nested", true); err != nil {
		t.Fatal(err)
	}
	if err := f.fs.WriteFileMode(f.ctx, ignoredFile, []byte("private\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestGitSwitchIgnoredKeepsOverlayAndOtherMount(t *testing.T) {
	f := ignoredSwitchFixture(t, scm.Change{Path: "cache/nested/sibling", Data: []byte("tracked\n")})
	f.fs.State.Mounts["/other"] = f.mount()
	if err := f.fs.WriteFile(f.ctx, "/other/private", []byte("other\n")); err != nil {
		t.Fatal(err)
	}
	if err := f.fs.WriteLink(f.ctx, "cache/link", []byte("/other/private"), fs.ModeSymlink|0777); err != nil {
		t.Fatal(err)
	}
	want := f.fs.State.Clone()
	f.ok("switch", "target")
	if f.mount().Branch != "target" {
		t.Fatal("did not switch")
	}
	want.Mounts["/project"] = f.mount()
	if !reflect.DeepEqual(want, f.fs.State) {
		t.Fatal("switch changed private files, directories, modification times or the other mount")
	}
	if data, err := f.fs.ReadFile(f.ctx, "cache/nested/sibling"); err != nil || string(data) != "tracked\n" {
		t.Fatalf("target sibling = %q, %v", data, err)
	}
}

func TestGitSwitchIgnoredTargetCollisions(t *testing.T) {
	for _, target := range []scm.Change{
		{Path: ignoredFile, Data: []byte("private\n")},
		{Path: ignoredFile + "/child"},
		{Path: "cache/nested"},
		{Path: "cache", Mode: fs.ModeSymlink | 0777, Data: []byte("/other")},
	} {
		t.Run(target.Path, func(t *testing.T) {
			f := ignoredSwitchFixture(t, target)
			before := f.fs.State.Clone()
			for _, cmd := range []string{"checkout", "switch"} {
				_, _, err := f.git(cmd, "target")
				if err == nil || !strings.Contains(err.Error(), "checkout would overwrite local changes: "+ignoredFile) {
					t.Fatalf("%s collision: %v", cmd, err)
				}
				if !reflect.DeepEqual(before, f.fs.State) {
					t.Fatalf("%s changed state despite collision", cmd)
				}
			}
		})
	}
}

func TestGitSwitchPreservesIgnoredWorkingDirectory(t *testing.T) {
	f := ignoredSwitchFixture(t, scm.Change{Path: "sibling"})
	if err := f.fs.Chdir(f.ctx, "cache/nested"); err != nil {
		t.Fatal(err)
	}
	f.ok("switch", "--detach", "v1.0")
	if data, err := f.fs.ReadFile(f.ctx, "data"); err != nil || string(data) != "private\n" {
		t.Fatalf("ignored file = %q, %v", data, err)
	}
}

func TestGitSwitchWorkingDirectoryCollisions(t *testing.T) {
	for _, change := range []scm.Change{
		{Path: "new/sub"}, {Path: "new"},
		{Path: "new", Mode: fs.ModeSymlink | 0777, Data: []byte("/other")},
	} {
		f := newSwitchFixture(t)
		if _, err := f.provider.Publish(f.ctx, "project", "other", f.base, []scm.Change{change}, "conflict"); err != nil {
			t.Fatal(err)
		}
		if err := f.fs.Mkdir(f.ctx, "new/sub", false); err != nil {
			t.Fatal(err)
		}
		if err := f.fs.Chdir(f.ctx, "new/sub"); err != nil {
			t.Fatal(err)
		}
		before := f.fs.State.Clone()
		if _, _, err := f.git("switch", "other"); err == nil || !strings.Contains(err.Error(), "does not contain the current directory") || !reflect.DeepEqual(before, f.fs.State) {
			t.Fatalf("directory conflict with %s (%v) did not preserve state: %v", change.Path, change.Mode, err)
		}
	}
}

func TestGitSwitchPrivateDirectoryCollisions(t *testing.T) {
	t.Run("incoming file", func(t *testing.T) {
		f := newSwitchFixture(t)
		change := scm.Change{Path: "incoming", Data: []byte("tracked\n")}
		if _, err := f.provider.Publish(f.ctx, "project", "other", f.base, []scm.Change{change}, "incoming"); err != nil {
			t.Fatal(err)
		}
		if err := f.fs.Mkdir(f.ctx, "incoming/empty", true); err != nil {
			t.Fatal(err)
		}
		f.ok("switch", "other")
		if data, err := f.fs.ReadFile(f.ctx, "incoming"); err != nil || string(data) != "tracked\n" {
			t.Fatalf("incoming file = %q, %v", data, err)
		}
	})
	t.Run("replaced tracked file", func(t *testing.T) {
		f := newSwitchFixture(t)
		if err := f.fs.Remove(f.ctx, "file.txt", false); err != nil {
			t.Fatal(err)
		}
		if err := f.fs.Mkdir(f.ctx, "file.txt", false); err != nil {
			t.Fatal(err)
		}
		before := f.fs.State.Clone()
		_, _, err := f.git("checkout", "other")
		if err == nil || !strings.Contains(err.Error(), "checkout would overwrite local changes: file.txt") || !reflect.DeepEqual(before, f.fs.State) {
			t.Fatalf("directory replacing tracked file did not block checkout: %v", err)
		}
	})
}

func TestGitSwitchPreservesSuspendedWorkingDirectories(t *testing.T) {
	for _, tc := range []struct{ script, want string }{
		{"cd new; result=$(cd ..; git switch -q --detach v1.0); test -d . && cat ../file.txt", "base\n"},
		{"{ cd new; pages 2; test -d . && cat ../file.txt; } | { git switch -q --detach v1.0; cat; }", "page 1\npage 2\nbase\n"},
	} {
		f := newSwitchFixture(t)
		var out, diagnostic bytes.Buffer
		status, err := pipeEngine(new(int)).Run(t.Context(), f.fs, tc.script, &out, &diagnostic)
		if err != nil || status != 0 || out.String() != tc.want || diagnostic.Len() != 0 || f.mount().Commit != f.base {
			t.Fatalf("%q: status %d, error %v, stdout %q, stderr %q", tc.script, status, err, out.String(), diagnostic.String())
		}
	}
}

func TestGitSwitchIgnoredGuards(t *testing.T) {
	for _, guard := range []string{"tracked", "untracked", "negated", "staged", "pending", "tree", "host", "provider", "repository"} {
		t.Run(guard, func(t *testing.T) {
			f := ignoredSwitchFixture(t, scm.Change{Path: "cache/nested/sibling"})
			write := func(p string) {
				t.Helper()
				if err := f.fs.WriteFile(f.ctx, p, []byte("dirty\n")); err != nil {
					t.Fatal(err)
				}
			}
			switch guard {
			case "tracked", "staged", "pending":
				write("file.txt") // tracked, even though it now matches .gitignore
				if guard != "tracked" {
					f.ok("add", "file.txt")
				}
				if guard == "pending" {
					f.ok("commit", "-m", "unpublished")
				}
			case "untracked":
				write("ordinary")
			case "negated":
				write("visible.local")
			case "tree":
				f.failReadIn = true
			}
			before := f.fs.State.Clone()
			call := &Call{FS: f.fs, Stdout: io.Discard, Stderr: io.Discard}
			var err error
			switch guard {
			case "host":
				err = CheckoutBranch(f.ctx, call, "target")
			case "provider", "repository":
				next := f.mount()
				if guard == "provider" {
					next.Provider = "another"
				} else {
					next.Repository = "another"
				}
				r := gitRepo{call, "/project", f.mount(), f.provider}
				err = r.switchMount(f.ctx, next, gitKeepIgnored, nil)
			default:
				_, _, err = f.git("switch", "target")
			}
			if err == nil || !reflect.DeepEqual(before, f.fs.State) {
				t.Fatalf("%s guard failed to preserve the workspace: %v", guard, err)
			}
		})
	}
}
