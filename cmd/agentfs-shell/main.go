// Command agentfs-shell is a small interactive shell for trying out an AgentFS
// workspace from a terminal. Every command loads the workspace state from a
// JSON file, runs in the virtual workspace, and saves the state back, the way
// an agent's state round-trips between tool calls.
//
// Usage:
//
//	agentfs-shell [--state FILE] [--mount PATH=DIR]... [-c SCRIPT]
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

const helpText = `AgentFS shell: commands run in a virtual workspace and never touch host files.

  :help    show this help
  :reset   start a fresh workspace, importing this run's --mount directories,
           or else the directories the session came from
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

There is no history or arrow-key editing. For both, run: rlwrap agentfs-shell
A macOS terminal accepts at most 1024 bytes in a typed or pasted line; use
rlwrap, pipe commands to agentfs-shell, or put them in a script file instead.
`

func main() {
	os.Exit(realMain(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr, isTerminal(os.Stdin)))
}

// realMain runs the program and returns its exit status.
func realMain(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, interactive bool) int {
	flags := flag.NewFlagSet("agentfs-shell", flag.ContinueOnError)
	flags.SetOutput(stderr)
	statePath := flags.String("state", "agentfs-state.json", "workspace state `file`")
	script := flags.String("c", "", "run `script` and exit with its status")
	var mounts mountFlags
	flags.Var(&mounts, "mount", "import host directory DIR as a Git repository at PATH (`PATH=DIR`, repeatable)")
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
	ws, err := openWorkspace(*statePath, mounts, *maxImport<<20, stderr)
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
		fmt.Fprintln(stderr, banner(ws))
	}
	return s.loop(ctx, stdin)
}

func isSet(flags *flag.FlagSet, name string) bool {
	set := false
	flags.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

func banner(ws *workspace) string {
	var mounted []string
	for _, p := range slices.Sorted(maps.Keys(ws.sources)) {
		mounted = append(mounted, fmt.Sprintf("%s (from %s)", p, ws.sources[p]))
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
	status         int              // status of the last command
	exited         bool             // the last command ran exit
	interrupted    bool             // the last command was interrupted
}

type readResult struct {
	line string
	err  error
}

// loop reads commands until end of input, :quit or exit, and returns the
// last command's status. A line that leaves a shell construct incomplete is
// joined with the following lines.
func (s *session) loop(ctx context.Context, in io.Reader) int {
	// Lines are read on demand, so a line typed while a command runs stays
	// in the terminal, which discards it on Ctrl-C.
	reader := bufio.NewReader(in)
	requests, results := make(chan struct{}), make(chan readResult)
	defer close(requests)
	go func() {
		for range requests {
			line, err := reader.ReadString('\n')
			results <- readResult{line, err}
		}
	}()
	reading := false
	var pending strings.Builder
	for {
		if s.interactive {
			if pending.Len() > 0 {
				fmt.Fprint(s.prompts, "> ")
			} else {
				fmt.Fprint(s.prompts, s.prompt())
			}
		}
		if !reading {
			requests <- struct{}{}
			reading = true
		}
		var read readResult
		select {
		case <-s.interrupts:
			fmt.Fprintln(s.stderr)
			pending.Reset()
			continue
		case read = <-results:
			reading = false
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
		if !strings.HasSuffix(line, "\n") {
			line += "\n"
		}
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
				if err := s.ws.reset(s.stderr); err != nil {
					fmt.Fprintf(s.stderr, "agentfs-shell: %v\n", err)
					s.status = 1
				} else {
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
		s.execute(ctx, script)
		if s.exited {
			return s.status
		}
		if s.interrupted {
			// Drop input that was already read past the interrupted line.
			_, _ = reader.Discard(reader.Buffered())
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

// execute runs one script. An interrupt cancels it.
func (s *session) execute(ctx context.Context, script string) {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	finished := make(chan struct{})
	defer close(finished)
	go func() {
		select {
		case <-s.interrupts:
			cancel()
		case <-finished:
		}
	}()
	status, exited, err := s.ws.run(runCtx, script, s.status, s.stdout, s.stderr)
	s.interrupted = runCtx.Err() != nil && ctx.Err() == nil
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
