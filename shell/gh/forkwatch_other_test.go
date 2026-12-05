//go:build !darwin

package gh

import "testing"

// watchForks is only implemented on darwin; elsewhere the tripwire
// executables are the process-spawn check.
func watchForks(*testing.T) func() int { return func() int { return 0 } }

const forkWatchAvailable = false
