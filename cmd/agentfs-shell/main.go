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
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

const helpText = `AgentFS shell: commands run in a virtual workspace and never touch host files.

  :help    show this help
  :reset   delete the state file and start a fresh workspace,
           importing the --mount directories again
  :quit    exit (or Ctrl-D, or exit [N])

Type help for the supported commands and help syntax for the shell syntax.
Ctrl-C stops a running command and discards its changes.

The workspace is saved to the state file (%s) after every command, so the
next run continues where you left off. Each --mount PATH=DIR imports DIR's
files read-only as one commit on branch main of an in-memory repository.
git add and git commit are saved in the state file. git push publishes to
the in-memory repository, which is lost when the program exits: after a push,
the next run asks you to run :reset.

There is no history or arrow-key editing. For both, run: rlwrap agentfs-shell
`

func main() {
	os.Exit(realMain(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr, isTerminal(os.Stdin)))
}

func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// realMain runs the program and returns its exit status.
func realMain(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, interactive bool) int {
	flags := flag.NewFlagSet("agentfs-shell", flag.ContinueOnError)
	flags.SetOutput(stderr)
	statePath := flags.String("state", "agentfs-state.json", "workspace state `file`")
	script := flags.String("c", "", "run `script` and exit with its status")
	var mounts mountFlags
	flags.Var(&mounts, "mount", "import host directory DIR read-only as a Git repository at `PATH=DIR` (repeatable)")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "agentfs-shell: unexpected argument %q\n", flags.Arg(0))
		return 2
	}
	ws, err := newWorkspace(*statePath, mounts)
	if err != nil {
		fmt.Fprintf(stderr, "agentfs-shell: %v\n", err)
		return 1
	}
	s := &session{ws: ws, stdout: stdout, stderr: stderr}
	if isSet(flags, "c") {
		s.execute(ctx, *script)
		return s.status
	}
	if interactive {
		interrupts := make(chan os.Signal, 1)
		signal.Notify(interrupts, os.Interrupt)
		defer signal.Stop(interrupts)
		s.interactive, s.interrupts = true, interrupts
		fmt.Fprintln(stderr, banner(ws))
		if _, err := ws.load(ctx); err != nil {
			fmt.Fprintf(stderr, "agentfs-shell: %v\n", err)
		}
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
	for _, m := range ws.mounts {
		mounted = append(mounted, fmt.Sprintf("%s (from %s)", m.path, m.dir))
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
	status         int              // status of the last command
}

var exitCommand = regexp.MustCompile(`^\s*exit(?:\s+(\d+))?\s*;?\s*$`)

// loop reads commands until end of input, :quit or exit, and returns the
// last command's status. A line that leaves a shell construct incomplete is
// joined with the following lines.
func (s *session) loop(ctx context.Context, in io.Reader) int {
	done := make(chan struct{})
	defer close(done)
	lines := make(chan string)
	go func() {
		defer close(lines)
		r := bufio.NewReader(in)
		for {
			line, err := r.ReadString('\n')
			if line != "" {
				if !strings.HasSuffix(line, "\n") {
					line += "\n"
				}
				select {
				case lines <- line:
				case <-done:
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	var pending strings.Builder
	for {
		if s.interactive {
			if pending.Len() > 0 {
				fmt.Fprint(s.stderr, "> ")
			} else {
				fmt.Fprint(s.stderr, s.prompt())
			}
		}
		var line string
		var ok bool
		select {
		case <-s.interrupts:
			fmt.Fprintln(s.stderr)
			pending.Reset()
			continue
		case line, ok = <-lines:
		}
		if !ok {
			if pending.Len() > 0 {
				// Let the shell report the unterminated construct.
				s.execute(ctx, pending.String())
			}
			if s.interactive {
				fmt.Fprintln(s.stderr)
			}
			return s.status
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
				if err := s.ws.reset(); err != nil {
					fmt.Fprintf(s.stderr, "agentfs-shell: %v\n", err)
					s.status = 1
				} else {
					fmt.Fprintln(s.stderr, "Started a fresh workspace.")
					s.status = 0
				}
				continue
			}
			if m := exitCommand.FindStringSubmatch(line); m != nil {
				if m[1] == "" {
					return s.status
				}
				code, _ := strconv.Atoi(m[1])
				return code & 0xff
			}
		}
		pending.WriteString(line)
		if incomplete(pending.String()) {
			continue
		}
		script := pending.String()
		pending.Reset()
		s.execute(ctx, script)
	}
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
	status, err := s.ws.run(runCtx, script, s.stdout, s.stderr)
	switch {
	case runCtx.Err() != nil && ctx.Err() == nil:
		fmt.Fprintln(s.stderr, "\ninterrupted; the workspace is unchanged")
	case err != nil:
		fmt.Fprintf(s.stderr, "agentfs-shell: %v\n", err)
	}
	s.status = status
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
