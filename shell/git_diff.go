package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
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
		return gitArgumentError("show", args, "git show HEAD or git show HEAD:<file>")
	}
	ref := "HEAD"
	if len(args) == 1 {
		ref = args[0]
	}
	ref, file, hasFile := strings.Cut(ref, ":")
	if ref == "" {
		if !hasFile {
			return fmt.Errorf("empty git show revision. Use git show HEAD")
		}
		return fmt.Errorf("unsupported git show index object %q. Use git show HEAD:<path> for a committed file or git diff --cached for staged changes", args[0])
	}
	if ref == "@" || strings.ContainsAny(ref, "~^") || strings.Contains(ref, "@{") || strings.Contains(ref, "..") {
		return fmt.Errorf("unsupported git show revision %q. Use git log -n 5 to find a commit ID, then git show <commit>", ref)
	}
	if hasFile {
		if strings.HasSuffix(file, "/") || strings.HasSuffix(file, "/.") {
			return fmt.Errorf("invalid Git object path %q. Use git show HEAD:<file>", file)
		}
		if strings.HasPrefix(file, "./") || strings.HasPrefix(file, "../") {
			absolute := r.call.FS.Abs(file)
			if !gitWithin(absolute, r.root) {
				return fmt.Errorf("Git object path outside mount %q. Use git show HEAD:<file> with a mount-relative file", file)
			}
			file = r.relative(absolute)
		}
		if !fs.ValidPath(file) || file == "." || strings.ContainsRune(file, 0) {
			return fmt.Errorf("invalid Git object path %q. Use git show HEAD:<file>", file)
		}
	}
	state := r.call.FS.State
	pending := state.Pending[r.root]
	localIndex := -1
	for i, p := range slices.Backward(pending) {
		if (ref == "HEAD" && i == len(pending)-1) || (ref != "" && strings.HasPrefix(p.ID, ref)) {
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
	for _, commit := range slices.Backward(commits) {
		if node, ok := commit.Changes[p]; ok {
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
	if change == 'T' {
		gitPatch(out, p, old, gitFile{})
		gitPatch(out, p, gitFile{}, new)
		return
	}
	a, b := gitQuotePath("a/"+p), gitQuotePath("b/"+p)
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
	fmt.Fprintf(out, "--- %s%s\n+++ %s%s\n", a, gitPathSeparator(a), b, gitPathSeparator(b))
	before, after := gitLines(old.data), gitLines(new.data)
	prefix, suffix := 0, 0
	for prefix < len(before) && prefix < len(after) && before[prefix] == after[prefix] {
		prefix++
	}
	for suffix < len(before)-prefix && suffix < len(after)-prefix && before[len(before)-1-suffix] == after[len(after)-1-suffix] {
		suffix++
	}
	oldEnd, newEnd := len(before)-suffix, len(after)-suffix
	edits := gitEdits(before[prefix:oldEnd], after[prefix:newEnd], prefix)
	gitPrintHunks(out, before, after, edits)
}

type gitEdit struct {
	oldStart, oldEnd int
	newStart, newEnd int
}

// gitEdits finds a shortest edit script using Myers' diagonal search.
// Bound the search for heavily rewritten files and emit one replacement in
// that case so patch size remains linear in the input size.
func gitEdits(before, after []string, offset int) []gitEdit {
	if len(before) == 0 || len(after) == 0 {
		return []gitEdit{{offset, offset + len(before), offset, offset + len(after)}}
	}
	const maxDistance = 256
	var trace [][]int
	for distance := 0; distance <= min(maxDistance, len(before)+len(after)); distance++ {
		row := make([]int, distance+1)
		for i := range row {
			diagonal := 2*i - distance
			x := 0
			if distance != 0 {
				previous := trace[distance-1]
				if gitInsertion(previous, i) {
					x = previous[i]
				} else {
					x = previous[i-1] + 1
				}
			}
			y := x - diagonal
			for x < len(before) && y < len(after) && before[x] == after[y] {
				x++
				y++
			}
			row[i] = x
			if x == len(before) && y == len(after) {
				return gitTraceEdits(trace, len(before), len(after), offset)
			}
		}
		trace = append(trace, row)
	}
	return []gitEdit{{offset, offset + len(before), offset, offset + len(after)}}
}

func gitInsertion(previous []int, i int) bool {
	return i == 0 || (i < len(previous) && previous[i-1] < previous[i])
}

func gitTraceEdits(trace [][]int, x, y, offset int) []gitEdit {
	edits := make([]gitEdit, len(trace))
	for distance := len(trace); distance > 0; distance-- {
		diagonal := x - y
		i := (diagonal + distance) / 2
		previous := trace[distance-1]
		if gitInsertion(previous, i) {
			x = previous[i]
			y = x - (diagonal + 1)
			edits[distance-1] = gitEdit{x + offset, x + offset, y + offset, y + offset + 1}
		} else {
			x = previous[i-1]
			y = x - (diagonal - 1)
			edits[distance-1] = gitEdit{x + offset, x + offset + 1, y + offset, y + offset}
		}
	}
	return edits
}

func gitPrintHunks(out io.Writer, before, after []string, edits []gitEdit) {
	const contextLines = 3
	for len(edits) != 0 {
		end := 1
		for end < len(edits) && edits[end].oldStart-edits[end-1].oldEnd <= 2*contextLines {
			end++
		}
		first, last := edits[0], edits[end-1]
		leading := min(contextLines, first.oldStart, first.newStart)
		trailing := min(contextLines, len(before)-last.oldEnd, len(after)-last.newEnd)
		oldPos := first.oldStart - leading
		fmt.Fprintf(out, "@@ -%s +%s @@\n", gitRange(oldPos, last.oldEnd+trailing), gitRange(first.newStart-leading, last.newEnd+trailing))
		for i := 0; i < end; {
			start := edits[i]
			gitPrintLines(out, ' ', before[oldPos:start.oldStart])
			j := i + 1
			for j < end && edits[j].oldStart == edits[j-1].oldEnd {
				j++
			}
			finish := edits[j-1]
			gitPrintLines(out, '-', before[start.oldStart:finish.oldEnd])
			gitPrintLines(out, '+', after[start.newStart:finish.newEnd])
			oldPos = finish.oldEnd
			i = j
		}
		gitPrintLines(out, ' ', before[oldPos:last.oldEnd+trailing])
		edits = edits[end:]
	}
}

func gitPathSeparator(quotedPath string) string {
	if !strings.HasPrefix(quotedPath, `"`) && strings.ContainsRune(quotedPath, ' ') {
		return "\t"
	}
	return ""
}

func gitQuotePath(name string) string {
	var quoted strings.Builder
	for i := 0; i < len(name); i++ {
		switch c := name[i]; c {
		case '\a':
			quoted.WriteString(`\a`)
		case '\b':
			quoted.WriteString(`\b`)
		case '\t':
			quoted.WriteString(`\t`)
		case '\n':
			quoted.WriteString(`\n`)
		case '\v':
			quoted.WriteString(`\v`)
		case '\f':
			quoted.WriteString(`\f`)
		case '\r':
			quoted.WriteString(`\r`)
		case '\\', '"':
			quoted.WriteByte('\\')
			quoted.WriteByte(c)
		default:
			if c < ' ' || c >= 127 {
				fmt.Fprintf(&quoted, `\%03o`, c)
			} else {
				quoted.WriteByte(c)
			}
		}
	}
	if quoted.Len() != len(name) {
		return `"` + quoted.String() + `"`
	}
	return name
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
