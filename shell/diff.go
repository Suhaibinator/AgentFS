package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strconv"
	"strings"
	"time"
)

type diffOptions struct {
	contextLines           int // -1 selects normal output
	labels                 []string
	brief, identical, text bool
	newFile, stripCR       bool
}

// Each changed text input needs a line index. Bound that allocation even
// when nearly every byte in a large file is a newline.
const maxDiffLines = 1 << 20

func diffLineCount(data []byte) int {
	if len(data) == 0 {
		return 0
	}
	// A final newline terminates its line rather than adding an empty one.
	return 1 + bytes.Count(data[:len(data)-1], []byte{'\n'})
}

func tooManyDiffLines(data []byte) bool {
	return len(data) > maxDiffLines && diffLineCount(data) > maxDiffLines
}

func (o *diffOptions) set(option, value string) error {
	switch option {
	case "-u":
		o.contextLines = max(o.contextLines, 3)
	case "-U":
		count, err := strconv.Atoi(value)
		if err != nil || count < 0 {
			return usageErrorf("invalid context length %q", value)
		}
		o.contextLines = max(o.contextLines, count)
	case "-L":
		if len(o.labels) == 2 {
			return usageErrorf("too many file labels")
		}
		o.labels = append(o.labels, value)
	case "-q":
		o.brief = true
	case "-s":
		o.identical = true
	case "-a":
		o.text = true
	case "-N":
		o.newFile = true
	case "--strip-trailing-cr":
		o.stripCR = true
	default:
		return usageErrorf("unsupported option %q", option)
	}
	return nil
}

func diffCommand(ctx context.Context, c *Call) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	options := diffOptions{contextLines: -1}
	names, err := parseTextOptions(c.Args, map[string]string{
		"--unified": "-u", "--unified=": "-U", "--label": "-L", "--brief": "-q",
		"--report-identical-files": "-s", "--text": "-a", "--new-file": "-N",
	}, []string{"-U", "-L"}, options.set)
	if err == nil && len(names) != 2 {
		err = usageErrorf("expected two files (use - for standard input)")
	}
	if err != nil {
		return diffError(c, fmt.Errorf("%w (supported form: %s)", err, commandForms["diff"]))
	}
	files, err := readDiffFiles(ctx, c, names, options.newFile)
	if err != nil {
		return err
	}
	old, new := files[0].data, files[1].data
	// GNU diff tests the first block of each input for a NUL byte.
	binary := !options.text && (bytes.IndexByte(old[:min(4096, len(old))], 0) >= 0 ||
		bytes.IndexByte(new[:min(4096, len(new))], 0) >= 0)
	if options.stripCR && !binary {
		old, new = stripDiffCR(old), stripDiffCR(new)
	}
	labels := [2]string{names[0], names[1]}
	copy(labels[:], options.labels)
	switch {
	case bytes.Equal(old, new):
		if options.identical {
			return writeText(c.Stdout, fmt.Sprintf("Files %s and %s are identical\n", labels[0], labels[1]))
		}
		return nil
	case options.brief:
		err = writeText(c.Stdout, fmt.Sprintf("Files %s and %s differ\n", labels[0], labels[1]))
	case binary:
		err = writeText(c.Stdout, fmt.Sprintf("Binary files %s and %s differ\n", labels[0], labels[1]))
	case tooManyDiffLines(old) || tooManyDiffLines(new):
		return diffError(c, fmt.Errorf("input exceeds %d lines. Use diff -q to compare without printing changes", maxDiffLines))
	case options.contextLines >= 0:
		for i := len(options.labels); i < 2; i++ {
			labels[i] = diffHeader(names[i], files[i].stamp)
		}
		if err := writeText(c.Stdout, fmt.Sprintf("--- %s\n+++ %s\n", labels[0], labels[1])); err != nil {
			return err
		}
		err = printUnifiedDiff(ctx, c.Stdout, old, new, options.contextLines, diffUnified)
	default:
		err = printNormalDiff(ctx, c.Stdout, old, new)
	}
	if err != nil {
		return err
	}
	return Exit(1)
}

func stripDiffCR(data []byte) []byte {
	if !bytes.Contains(data, []byte("\r\n")) {
		return data
	}
	return bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
}

func diffError(c *Call, err error) error {
	if err := reportTextOperand(c, "diff", err); err != nil {
		return err
	}
	return Exit(2)
}

type diffFile struct {
	data  []byte
	stamp int64
}

// Open both named files before reading stdin. A missing path must not drain
// a shared input descriptor, and "diff - -" compares stdin with itself.
func readDiffFiles(ctx context.Context, c *Call, names []string, newFile bool) ([2]diffFile, error) {
	var files [2]diffFile
	var failures [2]error
	var missing [2]bool
	stdin := -1
	for i, name := range names {
		if err := ctx.Err(); err != nil {
			return files, err
		}
		switch {
		case name == "-":
			stdin = i
			continue
		case name == "":
			failures[i], missing[i] = fs.ErrNotExist, true
			continue
		case i == 1 && name == names[0]:
			files[1], failures[1], missing[1] = files[0], failures[0], missing[0]
			continue
		}
		resolved, entry, err := resolveTextPath(ctx, c.FS, name)
		// -N covers absent paths, not failures fetching an existing blob.
		missing[i] = errors.Is(err, fs.ErrNotExist)
		if err == nil && entry.Mode.IsRegular() && entry.Mode.Perm()&0400 == 0 {
			err = fs.ErrPermission
		}
		if err == nil {
			files[i].stamp = c.FS.State.Modified[c.FS.Abs(resolved)]
			files[i].data, err = c.FS.ReadFile(ctx, resolved)
		}
		if isContextInterruption(err) || isLimitError(err) {
			return files, err
		}
		failures[i] = err
	}
	var status error
	for i, err := range failures {
		if err == nil || newFile && missing[i] && failures[1-i] == nil {
			continue
		}
		if err := reportTextOperand(c, "diff", c.fileDiagnostic("diff", names[i], err)); err != nil {
			return files, err
		}
		status = Exit(2)
	}
	if status != nil {
		return files, status
	}
	if stdin < 0 || names[0] == names[1] || c.Stdin == nil {
		return files, ctx.Err()
	}
	limit := defaultIntermediateBytes
	if c.shell != nil && c.shell.limit > 0 {
		limit = min(limit, c.shell.limit)
	}
	data, err := io.ReadAll(io.LimitReader(textContextReader{ctx, c.Stdin}, int64(limit)+1))
	if err != nil {
		if isContextInterruption(err) || isLimitError(err) || isBrokenPipe(err) {
			return files, err
		}
		return files, diffError(c, c.fileDiagnostic("diff", "-", err))
	}
	if len(data) > limit {
		return files, diffError(c, fmt.Errorf("standard input exceeds %d bytes", limit))
	}
	files[stdin].data = data
	return files, ctx.Err()
}

// Virtual entries have logical modification times. Use a fixed UTC epoch
// for unmodified paths, missing files and stdin. -L omits the timestamp.
func diffHeader(name string, stamp int64) string {
	quoted := gitQuotePath(name)
	if quoted == name && strings.Contains(name, " ") {
		quoted = strconv.Quote(name)
	}
	return quoted + "\t" + time.Unix(0, stamp).UTC().Format("2006-01-02 15:04:05.000000000 -0700")
}

func printNormalDiff(ctx context.Context, out io.Writer, old, new []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	before, after := gitLines(old), gitLines(new)
	edits, err := diffEdits(ctx, before, after)
	if err != nil {
		return err
	}
	for _, e := range edits {
		op := "c"
		if e.oldStart == e.oldEnd {
			op = "a"
		} else if e.newStart == e.newEnd {
			op = "d"
		}
		header := diffRange(e.oldStart, e.oldEnd) + op + diffRange(e.newStart, e.newEnd) + "\n"
		if err := writeText(out, header); err != nil {
			return err
		}
		if err := printDiffLines(ctx, out, "< ", before[e.oldStart:e.oldEnd]); err != nil {
			return err
		}
		if op == "c" {
			if err := writeText(out, "---\n"); err != nil {
				return err
			}
		}
		if err := printDiffLines(ctx, out, "> ", after[e.newStart:e.newEnd]); err != nil {
			return err
		}
	}
	return nil
}

func diffRange(start, end int) string {
	if end-start <= 1 {
		return strconv.Itoa(end)
	}
	return fmt.Sprintf("%d,%d", start+1, end)
}
