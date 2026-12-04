package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

func (r gitRepo) diff(ctx context.Context, cached bool) error {
	if cached {
		index := r.index()
		for _, p := range gitPaths(index) {
			base, err := r.base(ctx, p)
			if err != nil {
				return err
			}
			staged, err := r.nodeFile(index[p])
			if err != nil {
				return err
			}
			gitPatch(r.call.Stdout, r.relative(p), base, staged)
		}
		return nil
	}
	for _, p := range gitPaths(r.candidates(r.root)) {
		_, index, work, err := r.files(ctx, p)
		if err != nil {
			return err
		}
		if index.found {
			gitPatch(r.call.Stdout, r.relative(p), index, work)
		}
	}
	return nil
}

func (r gitRepo) show(ctx context.Context, args []string) error {
	if len(args) > 1 || (len(args) == 1 && strings.HasPrefix(args[0], "-")) {
		return fmt.Errorf("usage: git show [ref[:path]]")
	}
	ref := "HEAD"
	if len(args) == 1 {
		ref = args[0]
	}
	ref, file, hasFile := strings.Cut(ref, ":")
	if hasFile {
		file = path.Clean(file)
		if file == "." || file == ".." || path.IsAbs(file) || strings.HasPrefix(file, "../") {
			return fmt.Errorf("invalid Git object path %q", file)
		}
	}
	state := r.call.FS.State
	pending := state.Pending[r.root]
	localIndex := -1
	for i := len(pending) - 1; i >= 0; i-- {
		if (ref == "HEAD" && i == len(pending)-1) || (ref != "" && strings.HasPrefix(pending[i].ID, ref)) {
			if localIndex >= 0 {
				return fmt.Errorf("ambiguous commit %q", ref)
			}
			localIndex = i
		}
	}
	if localIndex >= 0 {
		commit := pending[localIndex]
		if hasFile {
			item, err := r.localFile(ctx, pending[:localIndex+1], path.Join(r.root, file))
			if err != nil {
				return err
			}
			if !item.found {
				return fs.ErrNotExist
			}
			_, err = r.call.Stdout.Write(item.data)
			return err
		}
		r.printCommit(commit.ID, commit.Message, false)
		for _, p := range gitPaths(commit.Changes) {
			old, err := r.localFile(ctx, pending[:localIndex], p)
			if err != nil {
				return err
			}
			new, err := r.nodeFile(commit.Changes[p])
			if err != nil {
				return err
			}
			gitPatch(r.call.Stdout, r.relative(p), old, new)
		}
		return nil
	}
	id := r.mount.Commit
	if ref != "HEAD" {
		var err error
		id, err = r.provider.Resolve(ctx, r.mount.Repository, ref)
		if err != nil {
			return err
		}
	}
	if hasFile {
		data, err := r.provider.ReadFile(ctx, r.mount.Repository, id, file)
		if err != nil {
			return err
		}
		_, err = r.call.Stdout.Write(data)
		return err
	}
	commits, err := r.provider.Log(ctx, r.mount.Repository, id, 1)
	if err != nil {
		return err
	}
	if len(commits) == 0 || commits[0].ID != id {
		return fmt.Errorf("commit %q not found", ref)
	}
	commit := commits[0]
	r.printCommit(commit.ID, commit.Message, false)
	parent := ""
	if len(commit.Parents) > 0 {
		parent = commit.Parents[0]
	}
	return r.showTree(ctx, parent, id, "")
}

func (r gitRepo) localFile(ctx context.Context, commits []vfs.LocalCommit, p string) (gitFile, error) {
	for i := len(commits) - 1; i >= 0; i-- {
		if node, ok := commits[i].Changes[p]; ok {
			return r.nodeFile(node)
		}
	}
	entries, err := r.provider.ReadDir(ctx, r.mount.Repository, r.mount.Commit, r.relative(path.Dir(p)))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return gitFile{}, err
	}
	for _, entry := range entries {
		if entry.Name == path.Base(p) {
			return r.remoteFile(ctx, r.mount.Commit, r.relative(p), entry)
		}
	}
	return gitFile{}, nil
}

func (r gitRepo) remoteFile(ctx context.Context, commit, p string, entry scm.Entry) (gitFile, error) {
	if entry.Name == "" || entry.Mode.IsDir() {
		return gitFile{}, nil
	}
	if entry.Mode.Type() == fs.ModeIrregular {
		return gitFile{mode: entry.Mode, found: true}, nil
	}
	data, err := r.provider.ReadFile(ctx, r.mount.Repository, commit, p)
	return gitFile{data, entry.Mode, true}, err
}

func (r gitRepo) showTree(ctx context.Context, parent, commit, dir string) error {
	list := func(ref string) (map[string]scm.Entry, error) {
		out := make(map[string]scm.Entry)
		if ref == "" {
			return out, nil
		}
		entries, err := r.provider.ReadDir(ctx, r.mount.Repository, ref, dir)
		if errors.Is(err, fs.ErrNotExist) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			out[entry.Name] = entry
		}
		return out, nil
	}
	oldEntries, err := list(parent)
	if err != nil {
		return err
	}
	newEntries, err := list(commit)
	if err != nil {
		return err
	}
	names := make(map[string]vfs.Node)
	for name := range oldEntries {
		names[name] = vfs.Node{}
	}
	for name := range newEntries {
		names[name] = vfs.Node{}
	}
	for _, name := range gitPaths(names) {
		p := path.Join(dir, name)
		oldEntry, newEntry := oldEntries[name], newEntries[name]
		old, err := r.remoteFile(ctx, parent, p, oldEntry)
		if err != nil {
			return err
		}
		new, err := r.remoteFile(ctx, commit, p, newEntry)
		if err != nil {
			return err
		}
		gitPatch(r.call.Stdout, p, old, new)
		if oldEntry.Mode.IsDir() || newEntry.Mode.IsDir() {
			oldRef, newRef := parent, commit
			if !oldEntry.Mode.IsDir() {
				oldRef = ""
			}
			if !newEntry.Mode.IsDir() {
				newRef = ""
			}
			if err := r.showTree(ctx, oldRef, newRef, p); err != nil {
				return err
			}
		}
	}
	return nil
}

func gitPatch(out io.Writer, p string, old, new gitFile) {
	change := gitChange(old, new)
	if change == ' ' {
		return
	}
	a, b := "a/"+p, "b/"+p
	if strings.ContainsAny(p, "\n\t\r\\\"") {
		a, b = fmt.Sprintf("%q", a), fmt.Sprintf("%q", b)
	}
	fmt.Fprintf(out, "diff --git %s %s\n", a, b)
	switch change {
	case 'A':
		fmt.Fprintf(out, "new file mode %s\n", gitMode(new.mode))
		a = "/dev/null"
	case 'D':
		fmt.Fprintf(out, "deleted file mode %s\n", gitMode(old.mode))
		b = "/dev/null"
	case 'M':
		if gitMode(old.mode) != gitMode(new.mode) {
			fmt.Fprintf(out, "old mode %s\nnew mode %s\n", gitMode(old.mode), gitMode(new.mode))
		}
	}
	if bytes.Equal(old.data, new.data) {
		return
	}
	if bytes.IndexByte(old.data, 0) >= 0 || bytes.IndexByte(new.data, 0) >= 0 {
		fmt.Fprintf(out, "Binary files %s and %s differ\n", a, b)
		return
	}
	fmt.Fprintf(out, "--- %s\n+++ %s\n", a, b)
	before, after := gitLines(old.data), gitLines(new.data)
	prefix, suffix := 0, 0
	for prefix < len(before) && prefix < len(after) && before[prefix] == after[prefix] {
		prefix++
	}
	for suffix < len(before)-prefix && suffix < len(after)-prefix && before[len(before)-1-suffix] == after[len(after)-1-suffix] {
		suffix++
	}
	start := max(0, prefix-3)
	oldEnd, newEnd := len(before)-suffix, len(after)-suffix
	trailing := min(3, suffix)
	fmt.Fprintf(out, "@@ -%s +%s @@\n", gitRange(start, oldEnd+trailing), gitRange(start, newEnd+trailing))
	gitPrintLines(out, ' ', before[start:prefix])
	gitPrintLines(out, '-', before[prefix:oldEnd])
	gitPrintLines(out, '+', after[prefix:newEnd])
	gitPrintLines(out, ' ', after[newEnd:newEnd+trailing])
}

func gitMode(mode fs.FileMode) string {
	switch {
	case mode.Type() == fs.ModeIrregular:
		return "160000"
	case mode&fs.ModeSymlink != 0:
		return "120000"
	case mode.Perm()&0111 != 0:
		return "100755"
	default:
		return "100644"
	}
}

func gitLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	lines := strings.SplitAfter(string(data), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func gitRange(start, end int) string {
	switch end - start {
	case 0:
		return fmt.Sprintf("%d,0", start)
	case 1:
		return fmt.Sprint(start + 1)
	default:
		return fmt.Sprintf("%d,%d", start+1, end-start)
	}
}

func gitPrintLines(out io.Writer, prefix byte, lines []string) {
	for _, line := range lines {
		fmt.Fprintf(out, "%c%s", prefix, line)
		if !strings.HasSuffix(line, "\n") {
			fmt.Fprint(out, "\n\\ No newline at end of file\n")
		}
	}
}
