package githttp

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io/fs"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
)

func TestBuildPackPreservesUntouchedEntries(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("Git is required to check pack compatibility")
	}
	dir := t.TempDir()
	run := func(input []byte, args ...string) string {
		t.Helper()
		cmd := exec.Command(git, args...)
		cmd.Dir = dir
		cmd.Stdin = bytes.NewReader(input)
		cmd.Env = append(cmd.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSuffix(string(out), "\n")
	}
	run(nil, "init", "-q", "--bare", "--object-format=sha1")
	blob := run([]byte("original"), "hash-object", "-w", "--stdin")
	link := run([]byte("spine/old"), "hash-object", "-w", "--stdin")
	subtree := run([]byte(fmt.Sprintf("100644 blob %s\told\n", blob)), "mktree")
	parent := run([]byte("Ancestor"), "-c", "user.name=Test User", "-c", "user.email=test@example.com", "commit-tree", subtree)
	root := run([]byte(fmt.Sprintf("120000 blob %s\tlink\n040000 tree %s\tspine\n100644 blob %s\tspine.txt\n160000 commit %s\tsubmodule\n040000 tree %s\tuntouched\n", link, subtree, blob, parent, subtree)), "mktree")
	parent = run([]byte("Base"), "-c", "user.name=Test User", "-c", "user.email=test@example.com", "commit-tree", root)

	var reads []string
	list := func(_ context.Context, dir string) ([]TreeEntry, error) {
		reads = append(reads, dir)
		switch dir {
		case "":
			return []TreeEntry{
				{Name: "untouched", Mode: fs.ModeDir, OID: subtree},
				{Name: "link", Mode: fs.ModeSymlink, OID: link},
				{Name: "spine", Mode: fs.ModeDir, OID: subtree},
				{Name: "spine.txt", Mode: 0o644, OID: blob},
				{Name: "submodule", Mode: fs.ModeIrregular, OID: run(nil, "rev-parse", root+":submodule")},
			}, nil
		case "spine":
			return []TreeEntry{{Name: "old", Mode: 0o644, OID: blob}}, nil
		default:
			t.Fatalf("unexpected tree read %q", dir)
			return nil, fs.ErrInvalid
		}
	}
	content := bytes.Repeat([]byte("echo hi\n"), 512)
	id, pack, err := buildPack(context.Background(), parent, []scm.Change{
		{Path: "spine/old", Delete: true},
		{Path: "spine/new", Mode: 0o755, Data: content},
		{Path: "newlink", Mode: fs.ModeSymlink, Data: []byte("spine/new")},
	}, "Test User", "test@example.com", "Update files", time.Unix(1000000000, 0).UTC(), list)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reads, []string{"", "spine"}) {
		t.Fatalf("trees read = %v", reads)
	}
	if count := binary.BigEndian.Uint32(pack[8:12]); count != 5 {
		t.Fatalf("packed objects = %d, want 5", count)
	}
	run(pack, "index-pack", "--stdin", "--strict")
	if got := run(nil, "cat-file", "-p", id); !strings.Contains(got, "parent "+parent+"\n") || !strings.HasSuffix(got, "\n\nUpdate files") {
		t.Fatalf("unexpected commit contents: %q", got)
	}
	tree := run(nil, "ls-tree", id)
	for _, expected := range []string{
		"120000 blob " + link + "\tlink",
		"100644 blob " + blob + "\tspine.txt",
		"160000 commit " + run(nil, "rev-parse", root+":submodule") + "\tsubmodule",
		"040000 tree " + subtree + "\tuntouched",
	} {
		if !strings.Contains(tree, expected) {
			t.Errorf("tree lacks %q: %s", expected, tree)
		}
	}
	newBlob := hashObject("blob", content)
	if got := run(nil, "ls-tree", id+":spine"); got != "100755 blob "+newBlob+"\tnew" {
		t.Fatalf("updated subtree = %q", got)
	}
	if got := run(nil, "cat-file", "-p", id+":newlink"); got != "spine/new" {
		t.Fatalf("symlink target = %q", got)
	}
	if got := run(nil, "cat-file", "-p", newBlob); got != strings.TrimSuffix(string(content), "\n") {
		t.Fatal("packed blob did not round trip")
	}
}

func TestDeleteLastFileEmitsEmptyRootTree(t *testing.T) {
	parent := strings.Repeat("1", 40)
	oldRoot := []TreeEntry{{Name: "nested", Mode: fs.ModeDir, OID: strings.Repeat("2", 40)}}
	list := func(_ context.Context, dir string) ([]TreeEntry, error) {
		if dir == "" {
			return oldRoot, nil
		}
		if dir == "nested" {
			return []TreeEntry{{Name: "last", Mode: 0o644, OID: strings.Repeat("3", 40)}}, nil
		}
		return nil, fs.ErrNotExist
	}
	id, pack, err := buildPack(context.Background(), parent, []scm.Change{{Path: "nested/last", Delete: true}}, "Test", "test@example.com", "Remove last file", time.Unix(1000000000, 0).UTC(), list)
	if err != nil {
		t.Fatal(err)
	}
	if count := binary.BigEndian.Uint32(pack[8:12]); count != 2 {
		t.Fatalf("packed objects = %d, want 2", count)
	}
	want := hashObject("commit", []byte("tree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nparent "+parent+"\nauthor Test <test@example.com> 1000000000 +0000\ncommitter Test <test@example.com> 1000000000 +0000\n\nRemove last file\n"))
	if id != want {
		t.Fatalf("commit = %s, want %s", id, want)
	}
}
