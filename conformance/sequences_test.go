//go:build darwin || linux

package conformance

import (
	"fmt"
	"strings"
	"testing"
)

// Enumerate every sequence of one, two, or three operations from this fixed
// alphabet. Prefixes run as independent cases so each intermediate tree, mode,
// and exit status is checked even if a later command would undo the difference.
func TestFilesystemOperationSequences(t *testing.T) {
	operations := []string{
		"echo short > slot",
		"mkdir slot",
		"rm -rf slot",
		"cp -R dir slot",
		"mv slot other",
		"cp -R slot other",
		"echo end >> slot",
	}
	var visit func(ids, commands []string)
	visit = func(ids, commands []string) {
		if len(ids) == 3 {
			return
		}
		for index, operation := range operations {
			nextIDs := append(ids, fmt.Sprint(index))
			// dash returns 2 for an invalid redirect target and macOS sh
			// returns 1. Both must reject it and preserve the same tree.
			nextCommands := append(commands, operation+" && echo ok || echo error")
			t.Run(strings.Join(nextIDs, "-"), func(t *testing.T) {
				compare(t, strings.Join(nextCommands, "\n"))
			})
			visit(nextIDs, nextCommands)
		}
	}
	visit(nil, nil)
}
