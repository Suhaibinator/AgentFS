//go:build darwin || linux

package conformance

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math/rand"
	"runtime"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/vfs"
)

func TestEditConformance(t *testing.T) {
	for _, tc := range []struct{ name, script string }{
		{"nested_mkdir", "mkdir -p new/one/two new/one/three"},
		{"mkdir_existing_alias", "mkdir -p dir/sub/.."},
		{"mkdir_intermediate_regular_file", "mkdir -p a.txt/../new"},
		{"mkdir_new_intermediate_parent", "mkdir -p dir/new/../other"},
		{"cp_new_executable", "cp bin/exe copied"},
		{"cp_keep_target_mode", "cp bin/exe a.txt"},
		{"cp_keep_executable_target_mode", "cp a.txt bin/exe"},
		{"cp_destination_directory", "cp a.txt b.txt dir/sub"},
		{"cp_recursive_contents", "cp -R dir/. emptydir"},
		{"cp_recursive_parent_alias_into_new_directory", "cp -R dir/sub/.. copied"},
		{"cp_new_directory_destination_with_slash", "cp -R dir copied/"},
		{"cp_recursive_merge", "mkdir dir/sub/sub && cp -R dir/sub emptydir && cp -R dir/sub emptydir"},
		{"cp_source_regular_with_slash", "cp a.txt/ copied"},
		{"cp_source_missing_component", "cp dir/missing/../a.txt copied"},
		{"cp_bad_destination_component", "cp a.txt b.txt/../copied"},
		{"cp_aliased_source_and_destination", "cp a.txt dir/sub/../../a.txt"},
		{"mv_replace_executable_target", "mv a.txt bin/exe"},
		{"mv_same_file_in_directory", "mv a.txt ."},
		{"mv_directory_dot_source", "mv dir/. emptydir"},
		{"mv_directory_parent_source", "mv dir/sub/.. emptydir"},
		{"mv_multiple", "mv a.txt 'two words' dir/sub"},
		{"mv_directory_onto_empty", "mkdir emptydir/dir && mv dir emptydir"},
		{"mv_directory_onto_nonempty", "mkdir -p emptydir/dir/sub && mv dir emptydir"},
		{"mv_new_directory_destination_with_slash", "mv dir moved/"},
		{"mv_source_regular_with_slash", "mv a.txt/ moved"},
		{"rm_force_absent", "rm -f dir/missing"},
		{"rm_invalid_traversal", "rm a.txt/../b.txt"},
		{"rm_recursive_recreate", "rm -R dir && mkdir -p dir/sub && cp b.txt dir/sub"},
		{"literal_dash_operands", "mkdir -- -dir && cp -- a.txt -dir && mv -- -dir/a.txt -file && rm -- -file"},
	} {
		t.Run(tc.name, func(t *testing.T) { compare(t, tc.script) })
	}
}

// BSD cp interprets a trailing source slash as copying the directory's
// contents. An unadorned source gives the intended nesting on both dialects.
func TestCopyTrailingSourceSlash(t *testing.T) {
	compareWith(t, "cp -R dir/ emptydir", "cp -R dir emptydir", nil)
}

func TestEditDialectConformance(t *testing.T) {
	for _, tc := range []struct{ name, script string }{
		{"copy_final_parent", "cp -R dir/sub/.. emptydir"},
		{"remove_regular_with_slash", "rm -f a.txt/"},
		{"remove_through_regular", "rm -f dir/a.txt/ghost"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// BSD reports an error for these exact operands. GNU copies the
			// parent directory in the first case and suppresses ENOTDIR in
			// the other two. AgentFS follows the BSD behavior.
			if runtime.GOOS == "darwin" {
				compare(t, tc.script)
				return
			}
			requireUnchangedFailure(t, tc.script)
		})
	}
}

// Every step is a fixed, relative command sequence. The generated order varies
// repeated overwrites and deletions without depending on missing input files.
func TestEditMutationSequences(t *testing.T) {
	const setup = "mkdir -p work/in work/out"
	steps := []string{
		"cp a.txt work/in/file && cp bin/exe work/in/file && mv work/in/file work/out/file",
		"cp bin/exe work/in/file && cp b.txt work/in/file && mv work/in/file work/out/file",
		"mkdir -p work/in/nest && cp b.txt work/in/nest/file && cp -R work/in/nest work/out",
		"rm -rf work/out && mkdir work/out",
		"cp 'two words' work/out/text && rm -f work/out/text",
		"cp dir/a.txt work/out/copy && mv work/out/copy work/in/copy",
	}
	for _, seed := range []int64{7, 29, 61, 103, 257, 557, 937, 1997} {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			random := rand.New(rand.NewSource(seed))
			var script strings.Builder
			script.WriteString(setup)
			for range 6 {
				script.WriteString(" && ")
				script.WriteString(steps[random.Intn(len(steps))])
			}
			compare(t, script.String())
		})
	}
}

func TestAppliedEditsAcrossMountAndScratch(t *testing.T) {
	ctx := context.Background()
	for _, mounted := range []bool{false, true} {
		t.Run(fmt.Sprintf("mounted=%t", mounted), func(t *testing.T) {
			state := vfs.NewState()
			var providers map[string]scm.Provider
			if mounted {
				provider := scm.NewMemory()
				commit, err := provider.Seed("repo", "main", map[string][]byte{
					"dir/a.txt":     []byte("old\n"),
					"dir/sub/b.txt": []byte("to be removed\n"),
				})
				if err != nil {
					t.Fatal(err)
				}
				state.Mounts["/project"] = vfs.Mount{Provider: "memory", Repository: "repo", Commit: commit, Branch: "main"}
				providers = map[string]scm.Provider{"memory": provider}
			}
			filesystem, err := vfs.Open(state, providers)
			if err != nil {
				t.Fatal(err)
			}
			if !mounted {
				if err := filesystem.Mkdir(ctx, "/project/dir/sub", true); err != nil {
					t.Fatal(err)
				}
				for name, data := range map[string]string{"dir/a.txt": "old\n", "dir/sub/b.txt": "to be removed\n"} {
					if err := filesystem.WriteFile(ctx, "/project/"+name, []byte(data)); err != nil {
						t.Fatal(err)
					}
				}
			}
			const script = `cd project
apply_patch <<'PATCH'
*** Begin Patch
*** Update File: dir/sub/../a.txt
*** Move to: dir/sub/../sub/moved.txt
@@
-old
+changed
*** Delete File: dir/sub/b.txt
*** End Patch
PATCH
cp -R dir copy && rm -R dir && mkdir -p dir/sub && mv copy/sub/moved.txt dir/sub/result.txt
find dir copy -type f | sort
cat dir/sub/result.txt
`
			var stdout, stderr bytes.Buffer
			status, err := shell.New().Run(ctx, filesystem, script, &stdout, &stderr)
			if err != nil || status != 0 || stderr.Len() != 0 || stdout.String() != "dir/sub/result.txt\nchanged\n" {
				t.Fatalf("status=%d err=%v stdout=%q stderr=%q", status, err, stdout.String(), stderr.String())
			}
			const invalidPatch = `apply_patch <<'PATCH'
*** Begin Patch
*** Add File: should-roll-back
+staged
*** Add File: dir/sub/result.txt/../escape.txt
+invalid
*** End Patch
PATCH
`
			stdout.Reset()
			stderr.Reset()
			status, err = shell.New().Run(ctx, filesystem, invalidPatch, &stdout, &stderr)
			if err != nil || status == 0 || stderr.Len() == 0 || stdout.Len() != 0 {
				t.Fatalf("invalid patch status=%d err=%v stdout=%q stderr=%q", status, err, stdout.String(), stderr.String())
			}
			for _, name := range []string{"should-roll-back", "dir/sub/escape.txt"} {
				if _, err := filesystem.Stat(ctx, name); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("stat after failed patch %s = %v", name, err)
				}
			}
			if mounted {
				data, err := filesystem.BaseFile(ctx, "/project/dir/a.txt")
				if err != nil || string(data) != "old\n" {
					t.Fatalf("base file = %q, %v", data, err)
				}
			}
			entry, err := filesystem.Stat(ctx, "/project/dir/sub/result.txt")
			if err != nil || entry.Mode.Perm() != fs.FileMode(0o644) {
				t.Fatalf("result mode = %v, %v", entry.Mode, err)
			}
		})
	}
}

// Native utilities can keep changes from earlier operands after a later
// operand fails. AgentFS stages each edit command and rolls back on error.
func TestEditMultiOperandRollback(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ name, script string }{
		{"mkdir", "mkdir created a.txt"},
		{"cp", "cp a.txt missing dir"},
		{"mv", "mv a.txt missing dir"},
		{"rm", "rm a.txt missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filesystem, err := vfs.Open(vfs.NewState(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := filesystem.Mkdir(ctx, "dir", false); err != nil {
				t.Fatal(err)
			}
			if err := filesystem.WriteFileMode(ctx, "a.txt", []byte("original"), 0755); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			status, err := shell.New().Run(ctx, filesystem, tc.script, &stdout, &stderr)
			if err != nil || status == 0 || stdout.Len() != 0 || stderr.Len() == 0 {
				t.Fatalf("status=%d err=%v stdout=%q stderr=%q", status, err, stdout.String(), stderr.String())
			}
			entry, err := filesystem.Stat(ctx, "a.txt")
			if err != nil || entry.Mode.Perm() != 0755 {
				t.Fatalf("source mode = %v, %v", entry.Mode, err)
			}
			data, err := filesystem.ReadFile(ctx, "a.txt")
			if err != nil || string(data) != "original" {
				t.Fatalf("source file = %q, %v", data, err)
			}
			for _, name := range []string{"created", "dir/a.txt"} {
				if _, err := filesystem.Stat(ctx, name); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("stat %s after failed edit = %v", name, err)
				}
			}
		})
	}
}

func TestMountedLinkEditConformance(t *testing.T) {
	for _, tc := range []struct{ name, script string }{
		{"move_existing_link", "mv dir/link dir/link-moved"},
		{"move_dangling_link", "mv dir/dangling dangling-moved"},
		{"move_link_over_link", "mv dir/link dir/dangling"},
		{"move_file_over_link", "mv b.txt dir/link"},
		{"move_link_over_file", "mv dir/link dir/a.txt"},
		{"move_directory_with_links", "mv dir moved"},
		{"recursive_copy_upper", "cp -R dir copied"},
		{"copy_link_over_file", "cp -R dir/dangling dir/a.txt"},
		{"remove_links", "rm dir/link dir/dangling"},
		{"remove_directory_with_links", "rm -R dir"},
	} {
		t.Run(tc.name, func(t *testing.T) { compareLinks(t, tc.script) })
	}
}

// BSD cp -r follows link targets. Its -R spelling provides the same
// physical traversal as GNU cp -r and AgentFS cp -r.
func TestMountedLinkCopyLowercase(t *testing.T) {
	const script = "cp -r dir copied"
	reference := script
	if runtime.GOOS == "darwin" {
		reference = "cp -R dir copied"
	}
	compareFixtures(t, script, reference, nil, true)
}

// Text operands can follow links inside the mount. Editing commands cannot
// use a link to redirect an operation to a different virtual path.
func TestMountedDirectoryLinkTraversalBoundary(t *testing.T) {
	ctx := context.Background()
	provider := scm.NewMemory()
	commit, err := provider.Seed("repo", "main", map[string][]byte{"target/child": []byte("original")})
	if err != nil {
		t.Fatal(err)
	}
	commit, err = provider.Publish(ctx, "repo", "main", commit, []scm.Change{
		{Path: "link", Mode: fs.ModeSymlink | 0777, Data: []byte("target")},
	}, "add a relative link")
	if err != nil {
		t.Fatal(err)
	}
	state := vfs.NewState()
	state.Mounts["/project"] = vfs.Mount{Provider: "memory", Repository: "repo", Commit: commit, Branch: "main"}
	filesystem, err := vfs.Open(state, map[string]scm.Provider{"memory": provider})
	if err != nil {
		t.Fatal(err)
	}
	if err := filesystem.Chdir(ctx, "/project"); err != nil {
		t.Fatal(err)
	}
	for script, want := range map[string]string{"cat link/child": "original", "cat <link/child": "original", "rg original link/child": "original\n", "grep original link/child": "original\n"} {
		var stdout, stderr bytes.Buffer
		status, err := shell.New().Run(ctx, filesystem, script, &stdout, &stderr)
		if err != nil || status != 0 || stdout.String() != want || stderr.Len() != 0 {
			t.Errorf("%s: status=%d err=%v stdout=%q stderr=%q", script, status, err, stdout.String(), stderr.String())
		}
	}
	for _, script := range []string{"cd link", "cp link/child copied", "rm -r link/child", "echo overwrite >link/child"} {
		t.Run(script, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			status, err := shell.New().Run(ctx, filesystem, script, &stdout, &stderr)
			if err != nil || status == 0 || stdout.Len() != 0 || stderr.Len() == 0 || state.Cwd != "/project" {
				t.Fatalf("status=%d err=%v stdout=%q stderr=%q cwd=%q", status, err, stdout.String(), stderr.String(), state.Cwd)
			}
			if data, err := filesystem.ReadFile(ctx, "target/child"); err != nil || string(data) != "original" {
				t.Fatalf("target = %q, %v", data, err)
			}
			if _, err := filesystem.Stat(ctx, "copied"); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("stat destination of refused traversal = %v", err)
			}
		})
	}
}
