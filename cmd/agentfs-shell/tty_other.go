//go:build !unix

package main

import (
	"io"
	"os"
)

// newLineEditor returns nil: lines are read without editing.
func newLineEditor(io.Reader, io.Writer, <-chan os.Signal, func() *history) lineEditor { return nil }
