// Command agentfs-shell is a small interactive shell for trying out an AgentFS
// workspace from a terminal. Every command loads the workspace state from a
// state file (a vfs.EncodeState snapshot), runs in the virtual workspace, and
// saves the state back, the way an agent's state round-trips between tool
// calls.
//
// Usage:
//
//	agentfs-shell [--state FILE] [--mount PATH=DIR]... [--github PATH=OWNER/REPO[@REF]]...
//	              [--allow-writes] [--max-import MiB] [-c SCRIPT]
package main

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strings"

	"golang.org/x/term"
	"mvdan.cc/sh/v3/syntax"
)

const helpText = `AgentFS shell: commands run in a virtual workspace and never touch host files.

  :help    show this help
  :reset   start a fresh workspace from this run's --mount and --github
           flags, or else from the directories and repositories the
           session came from
  :quit    exit (or Ctrl-D, or exit [N])

Type help for the supported commands and help syntax for the shell syntax.
Each line runs as one script. The directory, variables, functions and $?
carry over to the next line; set -e and other shell options do not.
Ctrl-C stops a running command and discards its changes.

The session is saved in the state file (%[1]s) after every command, and its
repositories in %[1]s` + remoteSuffix + `, which holds a full copy of every
imported file. The next run continues where you left off, with or without
--mount flags. --mount PATH=DIR imports DIR's files as one commit on branch
main of a repository mounted at PATH, for paths the session does not mount
yet. Imports are capped at --max-import MiB (default 64). git commit and
git push persist between runs. Without the state file, the next run starts a
fresh workspace on the saved repositories.

--github PATH=OWNER/REPO[@REF] mounts a GitHub repository at PATH, at a
branch, tag or commit, or by default at its default branch. Files are read
from GitHub as commands need them, and gh pr, issue, run and api commands
work inside the mount. GitHub mounts are read-only: you can edit, git add,
git commit and git diff, but git push and gh commands that change GitHub are
refused unless agentfs-shell runs with --allow-writes. The token comes from
GITHUB_TOKEN, GH_TOKEN or gh auth token and is never saved. A GitHub mount
stays at the commit it started on, across runs; :reset mounts the latest
commit of its branch.

In a terminal, lines are edited as in Bash. Left, Right, Home, End, Ctrl-A,
Ctrl-E, Alt-B and Alt-F move; Backspace, Delete, Ctrl-U, Ctrl-K and Ctrl-W
delete, and Ctrl-Y puts back what they deleted. Up and Down recall earlier
commands, a multi-line command as one, and Ctrl-L clears the screen. The
last 1000 commands are kept in %[1]s` + historySuffix + `.
`

// defaultStatePath names the state file without --state: a vfs.EncodeState
// snapshot, which is Zstandard-compressed protobuf.
const defaultStatePath = "agentfs-state.pb.zst"

func main() {
	os.Exit(realMain(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr, isTerminal(os.Stdin)))
}

// realMain runs the program and returns its exit status.
func realMain(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, interactive bool) int {
	flags := flag.NewFlagSet("agentfs-shell", flag.ContinueOnError)
	flags.SetOutput(stderr)
	statePath := flags.String("state", defaultStatePath, "workspace state `file`")
	script := flags.String("c", "", "run `script` and exit with its status")
	var mounts []mountSpec
	flags.Var(mountFlag{specs: &mounts}, "mount", "import host directory DIR as a Git repository at PATH (`PATH=DIR`, repeatable)")
	flags.Var(mountFlag{specs: &mounts, github: true}, "github", "mount GitHub repository OWNER/REPO at PATH, at branch, tag or commit REF or the default branch (`PATH=OWNER/REPO[@REF]`, repeatable)")
	allowWrites := flags.Bool("allow-writes", false, "allow git push and gh commands that change GitHub repositories")
	maxImport := flags.Int64("max-import", defaultMaxImportBytes>>20, "import at most `MiB` of files at once")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "agentfs-shell: unexpected argument %q\n", flags.Arg(0))
		return 2
	}
	if *maxImport <= 0 || *maxImport > 1<<20 {
		fmt.Fprintln(stderr, "agentfs-shell: --max-import must be between 1 and 1048576 MiB")
		return 2
	}
	ws, err := openWorkspace(ctx, *statePath, mounts, *maxImport<<20, *allowWrites, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "agentfs-shell: %v\n", err)
		return 1
	}
	s := &session{ws: ws, stdout: stdout, stderr: stderr}
	if isSet(flags, "c") {
		ws.startOver = "Remove " + ws.statePath + " to start a fresh workspace on the saved repositories"
		s.execute(ctx, *script)
		return s.status
	}
	if interactive {
		interrupts := make(chan os.Signal, 1)
		signal.Notify(interrupts, os.Interrupt)
		defer signal.Stop(interrupts)
		s.interactive, s.interrupts, s.prompts = true, interrupts, promptWriter(stdout, stderr)
		s.editor = newLineEditor(stdin, stdout, interrupts, func() *history {
			hist, err := openHistory(ws.statePath + historySuffix)
			if err != nil {
				fmt.Fprintf(stderr, "agentfs-shell: %v; history is not saved\n", err)
			}
			return hist
		})
		ws.engine.Stdin = emptyStdinNote
		fmt.Fprintln(stderr, banner(ws))
	}
	return s.loop(ctx, stdin)
}

func shortCommit(id string) string { return id[:min(len(id), 12)] }

func isSet(flags *flag.FlagSet, name string) bool {
	set := false
	flags.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

func banner(ws *workspace) string {
	var mounted []string
	for _, p := range slices.Sorted(maps.Keys(ws.mounts)) {
		m := ws.mounts[p]
		if m.Provider != gitHubProviderName {
			mounted = append(mounted, fmt.Sprintf("%s (from %s)", p, cmp.Or(ws.sources[p], "?")))
			continue
		}
		access := "read-only"
		if ws.allowWrites {
			access = "writable"
		}
		ref := cmp.Or(m.Branch, m.DetachedAt, shortCommit(m.Commit))
		mounted = append(mounted, fmt.Sprintf("%s -> github.com/%s@%s (%s)", p, m.Repository, ref, access))
	}
	what := "no repositories mounted"
	if len(mounted) > 0 {
		what = "mounted " + strings.Join(mounted, ", ")
	}
	return fmt.Sprintf("AgentFS shell: %s; state in %s. Type :help for help.", what, ws.statePath)
}

// session reads commands and runs them one at a time.
type session struct {
	ws             *workspace
	stdout, stderr io.Writer
	interactive    bool
	interrupts     <-chan os.Signal // nil when not interactive
	prompts        io.Writer        // where interactive prompts go
	editor         lineEditor       // nil without line editing
	status         int              // status of the last command
	exited         bool             // the last command ran exit
	interrupted    bool             // the last command was interrupted
}

type readResult struct {
	line        string // "" at the end of input
	interrupted bool   // Ctrl-C at the prompt
}

// lineEditor reads lines from a terminal with editing and history.
type lineEditor interface {
	// readLine shows prompt and reads a line, without its newline. Ctrl-C
	// returns errInterrupted and Ctrl-D on an empty line returns io.EOF.
	readLine(prompt string) (string, error)
	// addHistory adds a command to the history and saves it.
	addHistory(command string) error
	// discardInput drops input read but not used yet.
	discardInput()
}

var errInterrupted = errors.New("interrupted")

// lines returns next, which shows prompt in an interactive session and reads
// the next line with its newline, discard, which drops input read ahead of
// the line that next returned last, and stop, which ends the reading.
func (s *session) lines(in io.Reader) (next func(prompt string) readResult, discard func(), stop func()) {
	if s.editor != nil {
		next = func(prompt string) readResult {
			line, err := s.editor.readLine(prompt)
			switch {
			case errors.Is(err, errInterrupted):
				return readResult{interrupted: true}
			case errors.Is(err, io.EOF):
				return readResult{}
			case err != nil:
				fmt.Fprintf(s.stderr, "agentfs-shell: %v\n", err)
				return readResult{}
			}
			return readResult{line: line + "\n"}
		}
		return next, s.editor.discardInput, func() {}
	}
	// Lines are read on demand, so a line typed while a command runs stays
	// in the terminal, which discards it on Ctrl-C.
	reader := bufio.NewReader(in)
	requests, results := make(chan struct{}), make(chan string)
	go func() {
		for range requests {
			line, _ := reader.ReadString('\n')
			results <- line
		}
	}()
	reading := false
	next = func(prompt string) readResult {
		if s.interactive {
			fmt.Fprint(s.prompts, prompt)
		}
		if !reading {
			requests <- struct{}{}
			reading = true
		}
		select {
		case <-s.interrupts:
			fmt.Fprintln(s.stderr)
			return readResult{interrupted: true}
		case line := <-results:
			reading = false
			if line != "" && !strings.HasSuffix(line, "\n") {
				line += "\n"
			}
			return readResult{line: line}
		}
	}
	discard = func() { _, _ = reader.Discard(reader.Buffered()) }
	return next, discard, func() { close(requests) }
}

// loop reads commands until end of input, :quit or exit, and returns the
// last command's status. A line that leaves a shell construct incomplete is
// joined with the following lines.
func (s *session) loop(ctx context.Context, in io.Reader) int {
	next, discard, stop := s.lines(in)
	defer stop()
	var pending strings.Builder
	for {
		prompt := continuationPrompt
		if pending.Len() == 0 {
			prompt = s.prompt()
		}
		read := next(prompt)
		if read.interrupted {
			pending.Reset()
			continue
		}
		if read.line == "" {
			// End of input. Ctrl-D at a continuation prompt drops the
			// unfinished command; elsewhere it ends the session.
			if s.interactive && pending.Len() > 0 {
				fmt.Fprintln(s.stderr)
				pending.Reset()
				continue
			}
			if pending.Len() > 0 {
				// Let the shell report the unterminated construct.
				s.execute(ctx, pending.String())
			}
			if s.interactive {
				fmt.Fprintln(s.stderr)
			}
			return s.status
		}
		line := read.line
		if pending.Len() == 0 {
			switch strings.TrimSpace(line) {
			case "":
				continue
			case ":quit":
				return s.status
			case ":help":
				fmt.Fprintf(s.stdout, helpText, s.ws.statePath)
				continue
			case ":reset":
				err := s.cancellable(ctx, func(ctx context.Context) error { return s.ws.reset(ctx, s.stderr) })
				switch {
				case s.interrupted:
					fmt.Fprintln(s.stderr, "\ninterrupted; the workspace is unchanged")
					s.status = 130
				case err != nil:
					fmt.Fprintf(s.stderr, "agentfs-shell: %v\n", err)
					s.status = 1
				default:
					fmt.Fprintln(s.stderr, "Started a fresh workspace.")
					s.status = 0
				}
				continue
			}
		}
		pending.WriteString(line)
		if incomplete(pending.String()) {
			continue
		}
		script := pending.String()
		pending.Reset()
		if s.editor != nil {
			if err := s.editor.addHistory(strings.TrimSuffix(script, "\n")); err != nil {
				fmt.Fprintf(s.stderr, "agentfs-shell: %v; history is no longer saved\n", err)
			}
		}
		s.execute(ctx, script)
		if s.exited {
			return s.status
		}
		if s.interrupted {
			// Drop input that was already read past the interrupted line.
			discard()
		}
	}
}

// promptWriter returns stdout when it is a terminal, so that a line editor
// such as rlwrap, which reads the program's output through its pty, sees the
// prompt as the last incomplete line. Otherwise prompts go to stderr and
// stdout carries only command output.
func promptWriter(stdout, stderr io.Writer) io.Writer {
	if f, ok := stdout.(*os.File); ok && isTerminal(f) {
		return stdout
	}
	return stderr
}

func (s *session) prompt() string {
	if s.status != 0 {
		return fmt.Sprintf("agentfs:%s [%d]$ ", s.ws.cwd, s.status)
	}
	return fmt.Sprintf("agentfs:%s$ ", s.ws.cwd)
}

// cancellable runs f with a context that an interrupt cancels, and records
// whether it was interrupted.
//
// It returns only after its watcher has stopped listening. A watcher left
// running could otherwise take the interrupt meant for the next command: once
// both an interrupt and finished are ready, select picks either.
func (s *session) cancellable(ctx context.Context, f func(context.Context) error) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	finished := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		select {
		case <-s.interrupts:
			cancel()
		case <-finished:
		}
	}()
	err := f(runCtx)
	s.interrupted = runCtx.Err() != nil && ctx.Err() == nil
	close(finished)
	<-stopped
	return err
}

// execute runs one script. An interrupt cancels it.
func (s *session) execute(ctx context.Context, script string) {
	var status int
	var exited bool
	err := s.cancellable(ctx, func(ctx context.Context) (err error) {
		status, exited, err = s.ws.run(ctx, script, s.status, s.stdout, s.stderr)
		return err
	})
	switch {
	case s.interrupted:
		fmt.Fprintln(s.stderr, "\ninterrupted; the workspace is unchanged")
	case err != nil:
		fmt.Fprintf(s.stderr, "agentfs-shell: %v\n", err)
	}
	s.status, s.exited = status, exited
}

// incomplete reports whether src ends inside an unfinished shell construct,
// such as an open quote, a here-document, a loop without done, or a trailing
// pipe, && or backslash.
func incomplete(src string) bool {
	file, err := syntax.NewParser().Parse(strings.NewReader(src), "")
	if err != nil {
		return syntax.IsIncomplete(err)
	}
	// The parser accepts a here-document or a line continuation that the
	// input ends inside, as Bash does at the end of a script.
	open := false
	syntax.Walk(file, func(node syntax.Node) bool {
		if r, ok := node.(*syntax.Redirect); ok && (r.Op == syntax.Hdoc || r.Op == syntax.DashHdoc) && !r.ClosePos.IsValid() {
			open = true
		}
		return !open
	})
	line := strings.TrimSuffix(src, "\n")
	backslashes := len(line) - len(strings.TrimRight(line, `\`))
	return open || backslashes%2 == 1
}

// isTerminal reports whether f is a terminal.
func isTerminal(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }
