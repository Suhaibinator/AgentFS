package shell

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
)

func applyPatch(ctx context.Context, c *Call) error {
	for _, arg := range c.Args {
		if len(arg) > 1 && strings.HasPrefix(arg, "-") {
			return usageErrorf("unsupported option %q", arg)
		}
	}
	var input string
	switch len(c.Args) {
	case 0:
		if c.Stdin == nil {
			return usageErrorf("a patch argument or standard input is required")
		}
		data, err := io.ReadAll(c.Stdin)
		if err != nil {
			return err
		}
		input = string(data)
	case 1:
		input = c.Args[0]
	default:
		return usageErrorf("expected at most one patch argument")
	}
	if input == "" {
		return usageErrorf("a patch argument or standard input is required")
	}
	lines := strings.Split(strings.TrimSuffix(input, "\n"), "\n")
	if lines[0] == "*** Begin Patch\r" {
		for i := range lines {
			lines[i] = strings.TrimSuffix(lines[i], "\r")
		}
	}
	if len(lines) < 3 || lines[0] != "*** Begin Patch" || lines[len(lines)-1] != "*** End Patch" {
		return errors.New("apply_patch: expected *** Begin Patch and *** End Patch")
	}
	return atomicEdit(c, func() error {
		for i := 1; i < len(lines)-1; {
			header := lines[i]
			start := i + 1
			i = start
			for i < len(lines)-1 && (!strings.HasPrefix(lines[i], "*** ") ||
				lines[i] == "*** End of File" || (i == start && strings.HasPrefix(header, "*** Update File: ") && strings.HasPrefix(lines[i], "*** Move to: "))) {
				i++
			}
			if err := applyPatchFile(ctx, c, header, lines[start:i]); err != nil {
				return fmt.Errorf("apply_patch: %s: %w", header, err)
			}
		}
		return nil
	})
}

func applyPatchFile(ctx context.Context, c *Call, header string, lines []string) error {
	op, name, ok := strings.Cut(header, ": ")
	if !ok || name == "" {
		return errors.New("expected a file operation and path")
	}
	switch op {
	case "*** Add File":
		for _, line := range lines {
			if !strings.HasPrefix(line, "+") {
				return errors.New("added lines must start with +")
			}
		}
		data := make([]string, 0, len(lines)+1)
		for _, line := range lines {
			data = append(data, line[1:])
		}
		return writePatchNewFile(ctx, c, name, []byte(strings.Join(append(data, ""), "\n")), 0644)
	case "*** Delete File":
		if len(lines) != 0 {
			return errors.New("unexpected content after delete header")
		}
		entry, err := c.FS.Stat(ctx, name)
		if err != nil {
			return err
		}
		if entry.Mode.IsDir() {
			return errors.New("expected a file")
		}
		c.transferFiles(c.FS.Abs(name), "")
		return c.FS.Remove(ctx, name, false)
	case "*** Update File":
		move := ""
		if len(lines) != 0 && strings.HasPrefix(lines[0], "*** Move to: ") {
			move = strings.TrimPrefix(lines[0], "*** Move to: ")
			if move == "" {
				return errors.New("expected a move destination")
			}
			lines = lines[1:]
		}
		if len(lines) == 0 && move == "" {
			return errors.New("expected an update hunk")
		}
		data, err := c.FS.ReadFile(ctx, name)
		if err != nil {
			return err
		}
		updated, err := applyPatchHunks(string(data), lines)
		if err != nil {
			return err
		}
		if move == "" {
			// A plain update overwrites the open file. A deletion or move
			// in this same patch may still detach it before commit.
			target := c.FS.Abs(name)
			c.transferFiles(target, target)
			return c.FS.WriteFile(ctx, name, []byte(updated))
		}
		entry, err := c.FS.Stat(ctx, name)
		if err != nil {
			return err
		}
		if err := writePatchNewFile(ctx, c, move, []byte(updated), entry.Mode); err != nil {
			return err
		}
		c.transferFiles(c.FS.Abs(name), "")
		return c.FS.Remove(ctx, name, false)
	default:
		return errors.New("unknown file operation")
	}
}

func writePatchNewFile(ctx context.Context, c *Call, name string, data []byte, mode fs.FileMode) error {
	if _, err := c.FS.Stat(ctx, name); err == nil {
		return fs.ErrExist
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if parent, _ := path.Split(name); parent != "" {
		if err := c.FS.Mkdir(ctx, parent, true); err != nil {
			return err
		}
	}
	return c.FS.WriteFileMode(ctx, name, data, mode)
}

func applyPatchHunks(data string, patch []string) (string, error) {
	finalNewline := strings.HasSuffix(data, "\n")
	var lines []string
	if data != "" {
		lines = strings.Split(strings.TrimSuffix(data, "\n"), "\n")
	}
	cursor := 0
	for len(patch) > 0 {
		header := patch[0]
		if header != "@@" && !strings.HasPrefix(header, "@@ ") {
			return "", errors.New("expected an @@ hunk header")
		}
		patch = patch[1:]
		if header != "@@" {
			anchor := slices.Index(lines[cursor:], header[3:])
			if anchor < 0 {
				return "", fmt.Errorf("hunk anchor %q not found", header[3:])
			}
			cursor += anchor + 1
		}
		var before, after []string
		eof := false
		hunkLines := 0
		for len(patch) > 0 && !strings.HasPrefix(patch[0], "@@") {
			line := patch[0]
			patch = patch[1:]
			if line == "*** End of File" {
				eof = true
				break
			}
			if line == "" {
				return "", errors.New("hunk lines must begin with space, +, or -")
			}
			hunkLines++
			switch line[0] {
			case ' ':
				before = append(before, line[1:])
				after = append(after, line[1:])
			case '-':
				before = append(before, line[1:])
			case '+':
				after = append(after, line[1:])
			default:
				return "", errors.New("hunk lines must begin with space, +, or -")
			}
		}
		if hunkLines == 0 {
			// Consecutive @@ headers narrow the context step by step, as
			// a class and then one of its methods locate a change.
			if !eof && len(patch) > 0 {
				continue
			}
			return "", errors.New("empty update hunk")
		}
		start := cursor
		if eof {
			start = len(lines) - len(before)
		}
		last := len(lines) - len(before)
		for start >= cursor && start <= last && !slices.Equal(lines[start:start+len(before)], before) {
			start++
		}
		if start < cursor || start > last {
			return "", errors.New("hunk context not found")
		}
		lines = slices.Replace(lines, start, start+len(before), after...)
		cursor = start + len(after)
	}
	if len(lines) > 0 && (finalNewline || data == "") {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n"), nil
}
