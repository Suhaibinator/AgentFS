package vfs

import (
	"errors"
	"io/fs"
	"strings"

	"github.com/Suhaibinator/AgentFS/scm"
)

// NullDevice is the virtual /dev/null. It reads as empty and discards writes.
// The device directory is synthesized and is never stored in State.
const NullDevice = "/dev/null"

const deviceDir = "/dev"

var errDeviceReserved = errors.New("the virtual /dev directory is read-only")

// deviceEntry describes a synthesized device path.
func deviceEntry(a string) (scm.Entry, bool) {
	switch a {
	case deviceDir:
		return directory(a), true
	case NullDevice:
		return scm.Entry{Name: "null", Mode: fs.ModeDevice | fs.ModeCharDevice | 0666}, true
	}
	return scm.Entry{}, false
}

// inDeviceDir reports whether a canonical path is /dev or beneath it.
func inDeviceDir(a string) bool {
	return a == deviceDir || strings.HasPrefix(a, deviceDir+"/")
}
