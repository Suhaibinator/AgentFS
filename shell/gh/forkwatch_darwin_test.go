//go:build darwin

package gh

import (
	"os"
	"syscall"
	"testing"
)

// watchForks reports whether this process forks or execs before the returned
// function is called. It uses kqueue EVFILT_PROC with NOTE_FORK|NOTE_EXEC on
// the test process itself, so it observes every child regardless of the
// executable path or how it was located.
func watchForks(t *testing.T) func() int {
	t.Helper()
	kq, err := syscall.Kqueue()
	if err != nil {
		t.Fatal(err)
	}
	change := syscall.Kevent_t{
		Ident:  uint64(os.Getpid()),
		Filter: syscall.EVFILT_PROC,
		Flags:  syscall.EV_ADD | syscall.EV_CLEAR,
		Fflags: syscall.NOTE_FORK | syscall.NOTE_EXEC,
	}
	if _, err := syscall.Kevent(kq, []syscall.Kevent_t{change}, nil, nil); err != nil {
		syscall.Close(kq)
		t.Fatal(err)
	}
	return func() int {
		defer syscall.Close(kq)
		events := make([]syscall.Kevent_t, 16)
		n, err := syscall.Kevent(kq, nil, events, &syscall.Timespec{})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
}

const forkWatchAvailable = true
