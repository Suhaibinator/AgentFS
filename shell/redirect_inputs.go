package shell

import (
	"bytes"
	"io"

	"github.com/Suhaibinator/AgentFS/vfs"
)

// Replacing the bytes of an open file doesn't move its read position,
// even if truncation leaves that position beyond the new end of file.
func (f *fileInput) refresh(data []byte) {
	offset, _ := f.Seek(0, io.SeekCurrent)
	f.Reset(data)
	_, _ = f.Seek(offset, io.SeekStart)
}

func (r *runner) refreshInputs(path string, data []byte) {
	for input, name := range r.inputs {
		if name == path {
			input.refresh(data)
		}
	}
}

// transferInputs records which open files survive a move or an in-place
// copy (source == target). A move displaces the previous target. Stage these
// changes until the whole edit succeeds, just like the overlay itself.
func (c *Call) transferInputs(source, target string) {
	if c.inputTransfers == nil {
		return
	}
	for input, name := range c.shell.inputs {
		if moved, ok := c.inputTransfers[input]; ok {
			name = moved
		}
		switch name {
		case source:
			from, _, _ := c.FS.MountFor(source)
			to, _, _ := c.FS.MountFor(target)
			if from == to {
				c.inputTransfers[input] = target
			} else {
				// Moving across filesystems copies and unlinks the source.
				c.inputTransfers[input] = ""
			}
		case target:
			c.inputTransfers[input] = ""
		}
	}
}

func (c *Call) commitInputTransfers(before, after *vfs.State) {
	for input, name := range c.shell.inputs {
		target, transferred := c.inputTransfers[input]
		if !transferred && before.Overlay[name] == after.Overlay[name] && before.Modified[name] == after.Modified[name] {
			continue
		}
		// Other atomic edits (including rm and sed -i) remove or replace
		// the directory entry. Retain its open bytes, detached from the name.
		if target == "" {
			delete(c.shell.inputs, input)
			continue
		}
		c.shell.inputs[input] = target
		if target == name {
			input.refresh(bytes.Clone(after.Blobs[after.Overlay[target].Ref]))
		}
	}
}
