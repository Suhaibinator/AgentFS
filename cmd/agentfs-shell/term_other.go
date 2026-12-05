//go:build !darwin && !linux

package main

import "os"

// isTerminal treats any character device as a terminal.
func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
