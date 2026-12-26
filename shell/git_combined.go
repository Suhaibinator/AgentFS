package shell

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
)

// Git's combined diff, as git show prints a merge commit by default (--cc),
// follows combine-diff.c: each result line records the parents it is new to,
// and the lines each parent lost before it are coalesced into one list.

// gitCombinedContext is the number of context lines around a hunk.
const gitCombinedContext = 3

// gitCombinedMaxParents is the most parents a line's flag word can record
// alongside the two marker bits.
const gitCombinedMaxParents = 62

// gitLostLine is a line that some parents have and the result lacks.
type gitLostLine struct {
	text    string
	parents uint64
}

// gitCombinedLine is a result line. The final line, one past the result, holds
// what the parents lost at the end of the file.
type gitCombinedLine struct {
	text string
	// Bit i records that the line is new relative to parent i. Bit n marks the
	// line for display, and bit n+1 hides the lost lines of a leading context
	// line.
	flag    uint64
	lost    []gitLostLine
	pending []gitLostLine
	// parentLine is the parent's line number when a hunk starts here.
	parentLine []int
}

// gitCombinedPath is one path that differs from every parent of a merge.
type gitCombinedPath struct {
	diffMode gitDiffMode
	path     string
	result   gitFile
	parents  []gitFile
	added    []bool
}

// showCombined prints the dense combined diff of a merge commit: for each path
// that differs from every parent, the hunks in which the result matches none
// of them. A clean merge has no patch.
func (r gitRepo) showCombined(ctx context.Context, parents []string, id string) error {
	if len(parents) > gitCombinedMaxParents {
		return writeText(r.call.Stdout, "\n")
	}
	var paths []gitCombinedPath
	for i, parent := range parents {
		var deltas []gitDelta
		if err := r.treeDeltas(ctx, parent, id, "", &deltas); err != nil {
			return err
		}
		slices.SortFunc(deltas, func(a, b gitDelta) int { return strings.Compare(a.path, b.path) })
		deltas, err := r.renames(ctx, deltas)
		if err != nil {
			return err
		}
		// Keep the paths that differ from every parent so far.
		if i == 0 {
			for _, delta := range deltas {
				paths = append(paths, gitCombinedPath{path: delta.path, result: delta.new})
			}
		}
		byPath := make(map[string]gitDelta, len(deltas))
		for _, delta := range deltas {
			byPath[delta.path] = delta
		}
		kept := paths[:0]
		for _, p := range paths {
			if delta, ok := byPath[p.path]; ok {
				p.parents = append(p.parents, delta.old)
				p.added = append(p.added, delta.from == "" && gitChange(delta.old, delta.new) == 'A')
				kept = append(kept, p)
			}
		}
		paths = kept
	}
	// Unlike other commits, a merge ends its message with a blank line even
	// when no patch follows.
	out := bytes.NewBufferString("\n")
	attrs := r.diffAttributes()
	for _, p := range paths {
		mode, err := attrs.mode(ctx, p.path)
		if err != nil {
			return err
		}
		p.diffMode = mode
		if err := gitCombinedPatch(ctx, out, p); err != nil {
			return err
		}
	}
	_, err := r.call.Stdout.Write(out.Bytes())
	return err
}

func gitCombinedMode(file gitFile) string {
	if !file.found {
		return "000000"
	}
	return gitMode(file.mode)
}

// gitCombinedPatch prints one path's combined diff, if it has hunks or its
// mode differs from a parent's.
func gitCombinedPatch(ctx context.Context, out io.Writer, p gitCombinedPath) error {
	n := len(p.parents)
	modeDiffers := false
	binary := p.diffMode.binary(p.result.data)
	for _, parent := range p.parents {
		modeDiffers = modeDiffers || gitCombinedMode(parent) != gitCombinedMode(p.result)
		binary = binary || p.diffMode.binary(parent.data)
	}
	deleted := !p.result.found
	added := !deleted && !slices.Contains(p.added, false)
	header := func() {
		fmt.Fprintf(out, "diff --cc %s\n", gitQuotePath(p.path))
		gitPatchIndex(out, p.parents, p.result)
		if !modeDiffers {
			return
		}
		if added {
			fmt.Fprintf(out, "new file mode %s\n", gitCombinedMode(p.result))
			return
		}
		if deleted {
			fmt.Fprint(out, "deleted file ")
		}
		modes := make([]string, n)
		for i, parent := range p.parents {
			modes[i] = gitCombinedMode(parent)
		}
		fmt.Fprintf(out, "mode %s", strings.Join(modes, ","))
		if !deleted {
			fmt.Fprintf(out, "..%s", gitCombinedMode(p.result))
		}
		fmt.Fprintln(out)
	}
	if binary {
		header()
		fmt.Fprintln(out, "Binary files differ")
		return nil
	}

	// The result needs one line number per parent. Bound the total for
	// octopus merges by the worst case for an ordinary two-parent merge.
	const maxCombinedLines = 4 * maxDiffLines
	resultCount := diffLineCount(p.result.data)
	if resultCount > maxDiffLines {
		return gitPatchLineLimit(p.path)
	}
	total := n * resultCount
	for _, parent := range p.parents {
		count := diffLineCount(parent.data)
		if count > maxDiffLines {
			return gitPatchLineLimit(p.path)
		}
		total += count
	}
	if total > maxCombinedLines {
		return fmt.Errorf("combined patch for %q exceeds %d lines across parent comparisons. Use git show <commit>:<path> for file contents", p.path, maxCombinedLines)
	}
	result := gitLines(p.result.data)
	cnt := len(result)
	lines := make([]gitCombinedLine, cnt+2)
	// All lines have the same number of parents. Share one backing array.
	parentLines := make([]int, len(lines)*n)
	for i := range lines {
		if i < cnt {
			lines[i].text = strings.TrimSuffix(result[i], "\n")
		}
		lines[i].parentLine = parentLines[:n:n]
		parentLines = parentLines[n:]
	}
	for i, parent := range p.parents {
		// A parent with the same content as an earlier one shares its diff.
		if j := slices.IndexFunc(p.parents[:i], func(other gitFile) bool { return bytes.Equal(other.data, parent.data) }); j >= 0 {
			gitReuseCombined(lines, i, j)
			continue
		}
		before := gitLines(parent.data)
		edits, err := diffEdits(ctx, before, result)
		if err != nil {
			return err
		}
		gitCombineParent(lines, before, edits, i)
	}
	if !gitCombinedHunks(lines, n) && !modeDiffers {
		return nil
	}
	header()
	from, to := gitQuotePath("a/"+p.path), gitQuotePath("b/"+p.path)
	if added {
		from = "/dev/null"
	}
	if deleted {
		to = "/dev/null"
	}
	fmt.Fprintf(out, "--- %s\n+++ %s\n", from, to)
	gitDumpCombined(out, lines, n)
	return nil
}

// gitCombineParent records the differences between one parent and the result
// in lines, as combine_diff does with a diff without context.
func gitCombineParent(lines []gitCombinedLine, before []string, edits []gitEdit, n int) {
	mask := uint64(1) << n
	cnt := len(lines) - 2 // exclude the two sentinel entries
	// Removed lines hang on the first added line or the line after the removal.
	for _, edit := range edits {
		bucket := &lines[edit.newStart]
		for _, line := range before[edit.oldStart:edit.oldEnd] {
			bucket.pending = append(bucket.pending, gitLostLine{strings.TrimSuffix(line, "\n"), mask})
		}
		for i := edit.newStart; i < edit.newEnd; i++ {
			lines[i].flag |= mask
		}
	}
	parentLine := 1
	for i := 0; i <= cnt; i++ {
		line := &lines[i]
		line.parentLine[n] = parentLine
		line.lost = gitCoalesceLost(line.lost, line.pending, mask)
		line.pending = nil
		for _, lost := range line.lost {
			if lost.parents&mask != 0 {
				parentLine++
			}
		}
		if i < cnt && line.flag&mask == 0 {
			parentLine++
		}
	}
	lines[cnt+1].parentLine[n] = parentLine
}

// gitReuseCombined records parent i, whose content equals parent j's, with
// parent j's differences.
func gitReuseCombined(lines []gitCombinedLine, i, j int) {
	imask, jmask := uint64(1)<<i, uint64(1)<<j
	for k := range lines {
		line := &lines[k]
		line.parentLine[i] = line.parentLine[j]
		for l := range line.lost {
			if line.lost[l].parents&jmask != 0 {
				line.lost[l].parents |= imask
			}
		}
		if line.flag&jmask != 0 {
			line.flag |= imask
		}
	}
}

// gitCombinedCoalesceCells bounds the table that matches one parent's lost
// lines with those of earlier parents. Git's table is quadratic without bound;
// past this size the lines are listed separately.
const gitCombinedCoalesceCells = 1 << 24

// gitCoalesceLost merges a parent's lost lines into the lines other parents
// lost at the same place, sharing the lines of their longest common
// subsequence as coalesce_lines does.
func gitCoalesceLost(base, lost []gitLostLine, mask uint64) []gitLostLine {
	if len(lost) == 0 {
		return base
	}
	if len(base) == 0 {
		return lost
	}
	width := len(lost) + 1
	// Check before multiplying, since a large table can overflow a 32-bit int.
	if len(base)+1 > gitCombinedCoalesceCells/width {
		return append(base, lost...)
	}
	const (
		match = iota
		fromBase
		fromNew
	)
	directions := make([]byte, (len(base)+1)*width)
	for i := range len(base) + 1 {
		directions[i*width] = fromBase
	}
	for j := 1; j <= len(lost); j++ {
		directions[j] = fromNew
	}
	// The table needs only the previous row of subsequence lengths.
	previous, current := make([]int, width), make([]int, width)
	for i := 1; i <= len(base); i++ {
		for j := 1; j <= len(lost); j++ {
			switch {
			case base[i-1].text == lost[j-1].text:
				current[j], directions[i*width+j] = previous[j-1]+1, match
			case current[j-1] >= previous[j]:
				current[j], directions[i*width+j] = current[j-1], fromNew
			default:
				current[j], directions[i*width+j] = previous[j], fromBase
			}
		}
		previous, current = current, previous
	}
	// Walk back from the end, collecting the merged list in reverse.
	out := make([]gitLostLine, 0, len(base)+len(lost))
	for i, j := len(base), len(lost); i != 0 || j != 0; {
		switch directions[i*width+j] {
		case match:
			line := base[i-1]
			line.parents |= mask
			out = append(out, line)
			i, j = i-1, j-1
		case fromNew:
			out = append(out, lost[j-1])
			j--
		default:
			out = append(out, base[i-1])
			i--
		}
	}
	slices.Reverse(out)
	return out
}

func gitCombinedInteresting(line gitCombinedLine, all uint64) bool {
	return line.flag&all != 0 || len(line.lost) > 0
}

// gitCombinedTail returns where a hunk's trailing context starts. A last line
// marked only for the lines lost before it is itself shown as context.
func gitCombinedTail(lines []gitCombinedLine, all uint64, begin, i int) int {
	if begin+1 <= i && lines[i-1].flag&all == 0 {
		i--
	}
	return i
}

// gitCombinedHunks marks the lines to show, as make_hunks does for a dense
// combined diff: a hunk whose differences all come from the same parents,
// other than from all of them, matches one parent and is not shown. It
// reports whether any line is shown.
func gitCombinedHunks(lines []gitCombinedLine, n int) bool {
	all, mark := uint64(1)<<n-1, uint64(1)<<n
	cnt := len(lines) - 2
	for i := 0; i <= cnt; i++ {
		if gitCombinedInteresting(lines[i], all) {
			lines[i].flag |= mark
		} else {
			lines[i].flag &^= mark
		}
	}
	for i := 0; i <= cnt; {
		for i <= cnt && lines[i].flag&mark == 0 {
			i++
		}
		if i > cnt {
			break
		}
		begin := i
		j := i + 1
		for ; j <= cnt; j++ {
			if lines[j].flag&mark != 0 {
				continue
			}
			// Continue the hunk through an interesting line within the
			// context span.
			lookahead := gitCombinedTail(lines, all, begin, j)
			lookahead = min(lookahead+gitCombinedContext, cnt+1)
			found := false
			for lookahead > 0 {
				lookahead--
				if lookahead < j {
					break
				}
				if lines[lookahead].flag&mark != 0 {
					found = true
					break
				}
			}
			if !found {
				break
			}
			j = lookahead
		}
		end := j
		var same uint64
		interesting := false
		for k := begin; k < end && !interesting; k++ {
			if diff := lines[k].flag & all; diff != 0 {
				if same == 0 {
					same = diff
				} else if same != diff {
					interesting = true
					break
				}
			}
			for _, lost := range lines[k].lost {
				if same == 0 {
					same = lost.parents
				} else if same != lost.parents {
					interesting = true
					break
				}
			}
		}
		if !interesting && same != all {
			for k := begin; k < end; k++ {
				lines[k].flag &^= mark
			}
		}
		i = end
	}
	return gitCombinedGiveContext(lines, n)
}

// gitCombinedNext finds the next line from i that is, or with uninteresting
// set is not, marked.
func gitCombinedNext(lines []gitCombinedLine, mark uint64, i, cnt int, uninteresting bool) int {
	for ; i <= cnt; i++ {
		if (lines[i].flag&mark == 0) == uninteresting {
			return i
		}
	}
	return i
}

// gitCombinedGiveContext marks context lines around the marked lines, joining
// hunks separated by short gaps, as give_context does.
func gitCombinedGiveContext(lines []gitCombinedLine, n int) bool {
	all, mark, noPreDelete := uint64(1)<<n-1, uint64(1)<<n, uint64(2)<<n
	cnt := len(lines) - 2
	i := gitCombinedNext(lines, mark, 0, cnt, false)
	if i > cnt {
		return false
	}
	for i <= cnt {
		for j := max(i-gitCombinedContext, 0); j < i; j++ {
			if lines[j].flag&mark == 0 {
				lines[j].flag |= noPreDelete
			}
			lines[j].flag |= mark
		}
		for {
			j := gitCombinedNext(lines, mark, i, cnt, true)
			if j > cnt {
				return true
			}
			k := gitCombinedNext(lines, mark, j, cnt, false)
			j = gitCombinedTail(lines, all, i, j)
			if k < j+gitCombinedContext {
				for ; j < k; j++ {
					lines[j].flag |= mark
				}
				i = k
				continue
			}
			i = k
			for end := min(j+gitCombinedContext, cnt+1); j < end; j++ {
				lines[j].flag |= mark
			}
			break
		}
	}
	return true
}

// gitDumpCombined prints the marked lines as hunks, as dump_sline does.
func gitDumpCombined(out io.Writer, lines []gitCombinedLine, n int) {
	mark, noPreDelete := uint64(1)<<n, uint64(2)<<n
	cnt := len(lines) - 2
	markers := strings.Repeat("@", n+1)
	for lno := 0; ; {
		heading := ""
		for lno <= cnt && lines[lno].flag&mark == 0 {
			if lno < cnt && gitHunkHeading(lines[lno].text) {
				heading = lines[lno].text
			}
			lno++
		}
		if lno > cnt {
			return
		}
		end := lno + 1
		for end <= cnt && lines[end].flag&mark != 0 {
			end++
		}
		resultLines := end - lno
		if end > cnt {
			resultLines--
		}
		var text strings.Builder
		text.WriteString(markers)
		for i := range n {
			start := lines[lno].parentLine[i]
			fmt.Fprintf(&text, " -%d,%d", start, lines[end].parentLine[i]-start)
		}
		fmt.Fprintf(&text, " +%d,%d %s", lno+1, resultLines, markers)
		if heading != "" {
			// Git prints the first 40 bytes up to, but not including, the last
			// one that is not a space.
			last := 0
			for i := 0; i < min(40, len(heading)); i++ {
				if !gitCombinedSpace(heading[i]) {
					last = i
				}
			}
			if last > 0 {
				text.WriteString(" ")
				text.WriteString(heading[:last])
			}
		}
		text.WriteByte('\n')
		for lno < end {
			line := lines[lno]
			lno++
			if line.flag&noPreDelete == 0 {
				for _, lost := range line.lost {
					for i := range n {
						text.WriteByte(gitCombinedSign(lost.parents, i, '-'))
					}
					text.WriteString(lost.text)
					text.WriteByte('\n')
				}
			}
			// The final line only holds what was lost at the end.
			if lno > cnt {
				break
			}
			for i := range n {
				text.WriteByte(gitCombinedSign(line.flag, i, '+'))
			}
			text.WriteString(line.text)
			text.WriteByte('\n')
		}
		io.WriteString(out, text.String())
	}
}

func gitCombinedSign(bits uint64, i int, sign byte) byte {
	if bits&(uint64(1)<<i) != 0 {
		return sign
	}
	return ' '
}

// gitCombinedSpace is C isspace in the C locale.
func gitCombinedSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\v' || c == '\f' || c == '\r'
}
