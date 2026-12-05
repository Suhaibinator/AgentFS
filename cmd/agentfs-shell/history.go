package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
)

const (
	// historySuffix names the file beside the state file that holds the
	// commands typed at the line editor.
	historySuffix = ".history"
	maxHistory    = 1000
)

// history holds the last maxHistory commands, oldest first. A command that
// spans several lines is one entry.
type history struct {
	entries []string
	path    string // the file it is saved in, or ""
}

// openHistory loads the history saved in path, a file with one JSON string
// per line. A missing file is an empty history. When the file cannot be
// read, the history is empty and not saved.
func openHistory(path string) (*history, error) {
	h := &history{path: path}
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return h, nil
	}
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", path)
	}
	var data []byte
	if err == nil {
		data, err = os.ReadFile(path)
	}
	if err != nil {
		h.path = ""
		return h, err
	}
	for line := range strings.Lines(string(data)) {
		var entry string
		if json.Unmarshal([]byte(line), &entry) == nil {
			h.push(entry)
		}
	}
	return h, nil
}

// push adds entry unless it is blank or repeats the last entry, and reports
// whether it did.
func (h *history) push(entry string) bool {
	if strings.TrimSpace(entry) == "" || len(h.entries) > 0 && h.entries[len(h.entries)-1] == entry {
		return false
	}
	h.entries = append(h.entries, entry)
	if len(h.entries) > maxHistory {
		h.entries = slices.Delete(h.entries, 0, len(h.entries)-maxHistory)
	}
	return true
}

// add adds entry as push does and saves the history. Once saving fails,
// the history is no longer saved.
func (h *history) add(entry string) error {
	if !h.push(entry) || h.path == "" {
		return nil
	}
	var data bytes.Buffer
	enc := json.NewEncoder(&data)
	enc.SetEscapeHTML(false)
	for _, e := range h.entries {
		if err := enc.Encode(e); err != nil {
			return err
		}
	}
	err := writeFileAtomic(h.path, data.Bytes())
	if err != nil {
		h.path = ""
	}
	return err
}
