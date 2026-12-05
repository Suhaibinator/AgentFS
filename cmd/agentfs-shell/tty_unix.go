//go:build unix

package main

import (
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"golang.org/x/term"
)

// ttyEditor edits lines on a terminal. The terminal is in raw mode only
// while a line is read, so commands run with the terminal's own settings.
type ttyEditor struct {
	in, out    *os.File
	ed         editor
	interrupts <-chan os.Signal
	signals    chan os.Signal

	mu    sync.Mutex
	saved *term.State // the settings to restore, while in raw mode
}

// newLineEditor returns an editor for stdin and stdout, or nil unless both
// are terminals and TERM names a terminal that can move the cursor.
// It loads the history with loadHistory.
func newLineEditor(stdin io.Reader, stdout io.Writer, interrupts <-chan os.Signal, loadHistory func() *history) lineEditor {
	in, ok := stdin.(*os.File)
	out, ok2 := stdout.(*os.File)
	if !ok || !ok2 || !canEdit(in, out) {
		return nil
	}
	t := &ttyEditor{in: in, out: out, interrupts: interrupts, signals: make(chan os.Signal, 1)}
	t.ed.history = loadHistory()
	go t.handleSignals()
	return t
}

func canEdit(in, out *os.File) bool {
	switch os.Getenv("TERM") {
	case "", "dumb":
		return false
	}
	return isTerminal(in) && isTerminal(out)
}

// readLine reads a line. Ctrl-C returns errInterrupted and Ctrl-D on an
// empty line returns io.EOF.
func (t *ttyEditor) readLine(prompt string) (string, error) {
	if err := t.makeRaw(); err != nil {
		return "", err
	}
	defer t.restore()
	// A SIGINT that arrived while the terminal was raw came from another
	// process, not Ctrl-C; drop it so it does not stop the next command.
	defer t.drainInterrupts()

	t.ed.start(prompt)
	t.write([]byte(newRow(t.width())))
	t.write(t.ed.redraw(t.width()))
	buf := make([]byte, 4096)
	for {
		switch t.ed.step() {
		case editAccept:
			t.write(t.ed.finish(t.width(), "\r\n"))
			return t.ed.line(), nil
		case editInterrupt:
			t.write(t.ed.finish(t.width(), "^C\r\n"))
			return "", errInterrupted
		case editEOF:
			t.write(t.ed.finish(t.width(), ""))
			return "", io.EOF
		case editSuspend:
			if err := t.suspend(); err != nil {
				return "", err
			}
			continue
		}
		t.write(t.ed.redraw(t.width()))
		n, err := t.in.Read(buf)
		t.ed.in = append(t.ed.in, buf[:n]...)
		if n == 0 && err != nil {
			t.write(t.ed.finish(t.width(), ""))
			return "", err
		}
	}
}

// suspend stops the program, as Ctrl-Z does in cooked mode, and redraws the
// line when it continues.
func (t *ttyEditor) suspend() error {
	t.write(t.ed.finish(t.width(), "\r\n"))
	t.restore()
	_ = syscall.Kill(os.Getpid(), syscall.SIGTSTP)
	if err := t.makeRaw(); err != nil {
		return err
	}
	t.write([]byte(newRow(t.width())))
	t.write(t.ed.redraw(t.width()))
	return nil
}

func (t *ttyEditor) addHistory(entry string) error {
	if t.ed.history == nil {
		return nil
	}
	return t.ed.history.add(entry)
}

// discardInput drops input read but not used yet, such as the rest of a
// pasted text.
func (t *ttyEditor) discardInput() { t.ed.in = nil }

func (t *ttyEditor) makeRaw() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	saved, err := term.MakeRaw(int(t.in.Fd()))
	if err != nil {
		return err
	}
	t.saved = saved
	sigs := []os.Signal{syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		sigs = append(sigs, syscall.SIGHUP)
	}
	signal.Notify(t.signals, sigs...)
	return nil
}

func (t *ttyEditor) restore() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.saved != nil {
		_ = term.Restore(int(t.in.Fd()), t.saved)
		t.saved = nil
	}
	signal.Stop(t.signals)
}

// handleSignals restores the terminal before SIGTERM or SIGHUP ends the
// program while it reads a line.
func (t *ttyEditor) handleSignals() {
	for sig := range t.signals {
		t.mu.Lock()
		if t.saved != nil {
			_ = term.Restore(int(t.in.Fd()), t.saved)
			t.saved = nil
		}
		signal.Reset(sig)
		_ = syscall.Kill(os.Getpid(), sig.(syscall.Signal))
		t.mu.Unlock()
	}
}

func (t *ttyEditor) drainInterrupts() {
	for {
		select {
		case <-t.interrupts:
		default:
			return
		}
	}
}

func (t *ttyEditor) width() int {
	w, _, err := term.GetSize(int(t.out.Fd()))
	if err != nil || w <= 0 {
		return 80
	}
	return w
}

func (t *ttyEditor) write(b []byte) { _, _ = t.out.Write(b) }
