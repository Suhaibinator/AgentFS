//go:build darwin || linux

package conformance

import (
	"bytes"
	"context"
	"regexp"
	"runtime"
	"testing"

	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/vfs"
)

func TestNavigationConformance(t *testing.T) {
	for _, tc := range []struct{ name, script string }{
		{"cd_directory_alias", "cd dir//sub/.././ && pwd"},
		{"cd_physical_alias", "cd -P dir/sub/.. && pwd -P"},
		{"cd_empty_path", "cd '' && pwd"},
		{"cd_path_after_separator", "cd -- dir/sub && pwd -L"},
		{"pwd_repeated_options", "pwd -LP"},
		{"ls_default", "ls"},
		{"ls_hidden", "ls -a"},
		{"ls_almost_all", "ls -A"},
		{"ls_combined_almost_all_all", "ls -Aa"},
		{"ls_directories_as_operands", "ls -d dir empty 'two words'"},
		{"ls_operands_reordered", "ls emptydir a.txt dir"},
		{"ls_valid_directory_after_missing", "ls missing dir"},
		{"ls_valid_operand_after_missing", "ls missing a.txt"},
		{"ls_file_trailing_slash", "ls a.txt/"},
		{"ls_file_parent_alias", "ls dir/a.txt/../a.txt"},
		{"find_starting_path_spelling", "find dir//sub/../ -maxdepth 1 | sort"},
		{"find_multiple_roots", "find dir a.txt bin -type f | sort"},
		{"find_valid_root_after_missing", "find missing a.txt -print"},
		{"find_file_trailing_slash", "find a.txt/"},
		{"find_basename_negated_class", "find . -type f -name '[!ab]*' | sort"},
		{"find_depth_interval", "find . -mindepth 1 -maxdepth 2 -type d | sort"},
		{"find_literal_bracket_pattern", "find . -name '[' | sort"},
		{"find_print_before_filter", "find dir -print -type f | sort"},
		{"find_pipe_status", "find . -maxdepth 0 -print | sort"},
	} {
		t.Run(tc.name, func(t *testing.T) { compare(t, tc.script) })
	}
}

func TestNavigationDialectConformance(t *testing.T) {
	for _, tc := range []struct{ name, script, gnuReference, bsdReference string }{
		// Debian sh folds a missing component followed by ".." in logical
		// mode. Physical mode checks each component, as the virtual
		// filesystem and macOS sh do here.
		{"cd_missing_parent", "cd dir/missing/.. && pwd", "cd -P dir/missing/.. && pwd", ""},
		// GNU applies the last of the dot entry flags. BSD always selects
		// -a when both are present, so give its oracle only the final flag.
		{"ls_all_and_almost_all", "ls -aA", "", "ls -A"},
		{"ls_almost_all_and_all", "ls -A -a", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reference := tc.gnuReference
			if runtime.GOOS == "darwin" {
				reference = tc.bsdReference
			}
			if reference == "" {
				reference = tc.script
			}
			compareWith(t, tc.script, reference, nil)
		})
	}
}

// Tree renders a project-specific format with line-drawing characters and no
// summary footer. Check its exact output through the shell.
func TestTreeNavigation(t *testing.T) {
	ctx := context.Background()
	filesystem, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := filesystem.Mkdir(ctx, "dir/sub", true); err != nil {
		t.Fatal(err)
	}
	if err := filesystem.Mkdir(ctx, "dir/.secret/inner", true); err != nil {
		t.Fatal(err)
	}
	if err := filesystem.WriteFile(ctx, "dir/sub/a.txt", []byte("a")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ script, want string }{
		{"tree -ad -L 2 dir//sub/../", "dir//sub/../\n├── .secret\n│   └── inner\n└── sub\n"},
		{"cd dir/sub && tree -L 1 ../.secret", "../.secret\n└── inner\n"},
		{"tree -d dir", "dir\n└── sub\n"},
	} {
		t.Run(tc.script, func(t *testing.T) {
			filesystem.State.Cwd = "/"
			var stdout, stderr bytes.Buffer
			status, err := shell.New().Run(ctx, filesystem, tc.script, &stdout, &stderr)
			if err != nil || status != 0 || stderr.Len() != 0 || stdout.String() != tc.want {
				t.Fatalf("status=%d err=%v stdout=%q stderr=%q; want %q", status, err, stdout.String(), stderr.String(), tc.want)
			}
		})
	}
}

// Use the same alias catalog for readers and mutators. Traversal must check
// canceled components before collapsing "..", including a regular file that
// would disappear from the normalized spelling.
func TestPathAliasConformance(t *testing.T) {
	for _, alias := range []struct{ name, path string }{
		{"dot", "./dir/./a.txt"},
		{"repeated_slashes", "dir//sub//..//a.txt"},
		{"nested_round_trip", "dir/sub/../sub/../a.txt"},
		{"missing_then_parent", "dir/sub/missing/../../a.txt"},
		{"file_then_parent", "dir/a.txt/../a.txt"},
		{"file_then_dot", "dir/a.txt/."},
	} {
		for _, command := range []struct{ name, prefix, suffix string }{
			{"ls", "ls -d ", ""},
			{"find", "find ", " -maxdepth 0"},
			{"copy", "cp ", " alias-copy"},
			{"move", "mv ", " alias-move"},
		} {
			t.Run(alias.name+"/"+command.name, func(t *testing.T) {
				compare(t, command.prefix+alias.path+command.suffix)
			})
		}
	}
}

func TestTreeUnixConformance(t *testing.T) {
	for _, args := range []string{"-L 1 .", "-ad -L 2 dir", "-d dir", "dir//sub/../"} {
		t.Run(args, func(t *testing.T) {
			compareWith(t, "tree "+args, "tree --noreport --charset UTF-8 -n -N "+args, nil)
		})
	}
}

// The virtual long format prints mode bits and the name. Drop the native
// link count, owner, group, size, and timestamp without splitting filenames.
func TestLongListingModeConformance(t *testing.T) {
	const script = "ls -ld a.txt dir bin/exe 'two words'"
	metadata := regexp.MustCompile(`(?m)^([d-][rwxstST-]{9})[+@.]? +[0-9]+ +[^ \n]+ +[^ \n]+ +[0-9]+ +[^ \n]+ +[^ \n]+ +[^ \n]+ +`)
	compareWith(t, script, script, func(output string) string {
		return metadata.ReplaceAllString(output, "${1} ")
	})
}

func TestMountedLinkNavigationConformance(t *testing.T) {
	for _, script := range []string{
		"find dir -type l | sort",
		"find dir/dangling -type l -print",
		"find dir/link -type f",
	} {
		t.Run(script, func(t *testing.T) { compareLinks(t, script) })
	}
}
