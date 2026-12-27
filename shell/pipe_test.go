package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

func TestSavedWorkingDirectories(t *testing.T) {
	engine := pipeEngine(new(int))
	engine.Commands["saved"] = func(_ context.Context, c *Call) error {
		var names []string
		for cwd, saved := range c.shell.savedCwds {
			if saved.shell == nil || saved.shell == c.shell {
				return fmt.Errorf("wrong saved shell at %s", *cwd)
			}
			names = append(names, saved.env["name"]+"="+*cwd)
		}
		slices.Sort(names)
		_, err := fmt.Fprintln(c.Stdout, strings.Join(names, " "))
		return err
	}
	// The pages command waits for the reader before writing its second
	// page. The substitution sees the parent, writer and reader suspended.
	script := "name=parent; { cd dir; name=writer; pages 2; } | " +
		"{ cd dir/sub; name=reader; echo \"$(cd /; saved)\"; cat; }; saved"
	var out, diagnostic bytes.Buffer
	status, err := engine.Run(t.Context(), syntaxWorkspace(t), script, &out, &diagnostic)
	const want = "parent=/w reader=/w/dir/sub writer=/w/dir\npage 1\npage 2\n\n"
	if err != nil || status != 0 || out.String() != want || diagnostic.Len() != 0 {
		t.Fatalf("status %d, error %v, stdout %q, stderr %q", status, err, out.String(), diagnostic.String())
	}
}

// pipeEngine has a few commands for watching pipelines from the inside.
//
//	relay    copies standard input to standard output in small pieces
//	pages N  writes N pages, calling Flush before each one after the first,
//	         and adds the pages it produced to *pages
//	quiet    writes one line, ignores a failed write and succeeds
func pipeEngine(pages *int) *Engine {
	engine := New()
	engine.Commands["relay"] = func(ctx context.Context, c *Call) error {
		buffer := make([]byte, 4096)
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			n, err := c.Stdin.Read(buffer)
			if n > 0 {
				if _, err := c.Stdout.Write(buffer[:n]); err != nil {
					return err
				}
			}
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
		}
	}
	engine.Commands["pages"] = func(_ context.Context, c *Call) error {
		var count int
		if _, err := fmt.Sscan(c.Args[0], &count); err != nil {
			return err
		}
		for page := 1; page <= count; page++ {
			if page > 1 {
				if err := c.Flush(); err != nil {
					return err
				}
			}
			*pages++
			if _, err := fmt.Fprintf(c.Stdout, "page %d\n", page); err != nil {
				return err
			}
		}
		return nil
	}
	engine.Commands["quiet"] = func(_ context.Context, c *Call) error {
		_, _ = io.WriteString(c.Stdout, "quiet\n")
		return nil
	}
	return engine
}

func TestStreamingPipelines(t *testing.T) {
	for _, tc := range []struct {
		name, script, stdout, stderr string
		status                       int
	}{
		// A reader that stops early ends its writer, as SIGPIPE does.
		{"early reader", `seq 1 1000000 | head -n 1; echo $?`, "1\n0\n", "", 0},
		{"early reader status", `set -o pipefail; seq 1 1000000 | head -n 1; echo $?`, "1\n141\n", "", 0},
		{"early reader errexit", `set -e -o pipefail; seq 1 1000000 | head -n 1; echo unreachable`, "1\n", "", 141},
		{"endless builtin loop", `while :; do echo y; done | head -n 3; echo $?`, "y\ny\ny\n0\n", "", 0},
		{"endless function", `yes() { while :; do echo "$1"; done; }; yes no | head -n 2`, "no\nno\n", "", 0},
		{"endless loop of one byte", `while :; do echo; done | head -n 1 | wc -l`, "1\n", "", 0},
		{"endless middle stage", `set -o pipefail; while :; do echo y; done | relay | head -n 2; echo $?`, "y\ny\n141\n", "", 0},
		{"endless loop of pipelines", `while echo y | cat; do true | true; done | head -n 1`, "y\n", "", 0},
		{"endless loop behind an inner pipe", `{ while echo y | cat; do true | true; done | relay; } | head -n 1`, "y\n", "", 0},
		{"endless loop behind inner pipes", `{ { while :; do echo y; done | relay; } | relay; } | { relay | head -n 1; }`, "y\n", "", 0},
		{"endless loop of substitutions", `while :; do echo "$(echo y | cat)"; done | relay | head -n 1`, "y\n", "", 0},
		{"three stages", `seq 1 100000 | grep 7 | head -n 2`, "7\n17\n", "", 0},

		// A utility dies alone, and a builtin takes its stage with it.
		{"utility dies alone", `{ seq 1 100000; echo "after $?" >&2; } | head -n 1`, "1\n", "after 141\n", 0},
		{"builtin ends the stage", `{ while :; do echo y; done; echo after >&2; } | head -n 1`, "y\n", "", 0},
		{"printf ends the stage", `set -o pipefail; { seq 1 100000; printf 'more\n'; echo after >&2; } | head -n 1; echo $?`, "1\n141\n", "", 0},
		{"ignored write error", `set -o pipefail; { seq 1 100000; quiet; echo "quiet $?" >&2; } 2>&1 | head -n 1; echo $?`, "1\n141\n", "", 0},
		{"unknown command into a closed pipe", `set -o pipefail; { seq 1 100000; nosuch; echo after; } 2>&1 | head -n 1; echo $?`, "1\n141\n", "", 0},
		{"diagnostic into a closed pipe", `{ seq 1 100000; cat /missing; echo $? > status; ls /missing; echo $? >> status; } 2>&1 | head -n 1; cat status`, "1\n141\n141\n", "", 0},
		{"shell diagnostic into a closed pipe", `{ seq 1 100000; echo > /missing/file; echo after > reached; } 2>&1 | head -n 1; test -e reached; echo $?`, "1\n1\n", "", 0},
		{"sourced utility dies alone", `echo 'seq 1 100000; echo "inside $?" > inside' > lib.sh; { . ./lib.sh; echo "outside $?" > outside; } | head -n 1; cat inside outside`, "1\ninside 141\noutside 0\n", "", 0},
		{"sourced builtin ends the stage", `echo 'seq 1 100000; echo more' > lib.sh; { source ./lib.sh; echo after > reached; } | head -n 1; test -e reached; echo $?`, "1\n1\n", "", 0},
		{"empty write to a closed pipe", `set -o pipefail; { seq 1 100000; echo -n; printf '%s' ''; echo after >&2; } | head -n 1; echo $?`, "1\n0\n", "after\n", 0},
		{"find -exec into a closed pipe", `{ seq 1 100000; find . -name a.txt -exec echo {} \; ; echo "find $?" >&2; } | head -n 1`, "1\n", "find 0\n", 0},
		{"reader that reads nothing", `set -o pipefail; echo ignored | true; echo $?`, "0\n", "", 0},
		{"reader that reads nothing, large", `set -o pipefail; seq 1 100000 | true; echo $?`, "141\n", "", 0},
		{"reader that fails", `set -o pipefail; seq 1 1000000 | cat --bad 2>/dev/null; echo $?; seq 1 1000000 | nosuch 2>/dev/null; echo $?`, "1\n127\n", "", 0},
		{"writer that fails", `set -o pipefail; cat /missing 2>/dev/null | wc -l; echo $?`, "0\n1\n", "", 0},
		{"closed pipe in a substitution", `x=$(seq 1 100000 | head -n 1); echo "$x $?"`, "1 0\n", "", 0},

		// What ran one stage after another still does.
		{"small stages keep their order", `{ echo a; ls /missing; } | cat /missing2 -`, "a\n", "ls: cannot access '/missing': No such file or directory\ncat: /missing2: No such file or directory\n", 1},
		{"statuses", `false | true; echo $?; true | false; echo $?; exit 3 | exit 4; echo $?`, "0\n1\n4\n", "", 0},
		{"pipefail picks the rightmost failure", `set -o pipefail; exit 3 | exit 4 | true; echo $?; exit 3 | true | true; echo $?`, "4\n3\n", "", 0},
		{"previous status in every stage", `false; echo $? | { echo $?; cat; }`, "1\n1\n", "", 0},
		{"files written by an earlier stage", `echo data > f | cat f`, "data\n", "", 0},
		{"standard input of the first stage", `cat < a.txt | cat`, "alpha\n", "", 0},
		{"both streams", `{ echo out; echo err >&2; } 2>&1 | cat`, "out\nerr\n", "", 0},

		// Stages are subshells, also across the turns they take.
		{"stage state", `x=outer; { x=writer; cd dir; seq 1 100000; echo "$x $PWD" >&2; } | { x=reader; cd /; wc -l; echo "$x $PWD"; }; echo "$x $PWD"`,
			"100000\nreader /\nouter /w\n", "writer /w/dir\n", 0},
		{"stage functions", `f() { echo outer; }; { f() { seq 1 100000; }; f; } | { f() { wc -l; }; f; }; f`, "100000\nouter\n", "", 0},
		{"stage options", `seq 1 100000 | { set -e; wc -l; false; echo unreachable; }; echo "$? continues"`, "100000\n1 continues\n", "", 0},
		{"substitution reading a pipe", `seq 1 100000 | { n=$(wc -l); echo "lines $n"; }`, "lines 100000\n", "", 0},
		{"read loop", `printf 'a b\nc d\n' | while read first second; do echo "$second $first"; done`, "b a\nd c\n", "", 0},
		{"read leaves the rest", `seq 1 100000 | { read first; read second; echo "$first $second"; wc -l; }`, "1 2\n99998\n", "", 0},

		// Pipelines inside pipelines.
		{"inner writer", `{ seq 1 100000 | relay; } | head -n 2`, "1\n2\n", "", 0},
		{"inner reader", `seq 1 100000 | { relay | relay; } | tail -n 1`, "100000\n", "", 0},
		{"inner reader stops early", `set -o pipefail; seq 1 100000 | { head -n 1 | relay; }; echo $?`, "1\n141\n", "", 0},
		{"inner pipelines in a loop", `for i in 1 2 3; do seq 1 100000 | relay | wc -l; done | relay | sort -u`, "100000\n", "", 0},
		{"function stages", `gen() { seq 1 "$1"; }; count() { relay | wc -l; }; gen 100000 | count`, "100000\n", "", 0},
		{"find -exec in a stage", `find . -name '*.txt' -exec cat {} \; | sort | head -n 1`, "alpha\n", "", 0},

		// Every byte arrives, in order, whatever the piece sizes.
		{"byte count", `seq 1 100000 | wc -c`, "588895\n", "", 0},
		{"relayed byte count", `seq 1 100000 | relay | relay | relay | wc -c`, "588895\n", "", 0},
		{"relayed order", `seq 1 100000 | relay | relay | sed -n 54321p`, "54321\n", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var pages int
			var out, diagnostic bytes.Buffer
			before := runtime.NumGoroutine()
			status, err := pipeEngine(&pages).Run(t.Context(), syntaxWorkspace(t), tc.script, &out, &diagnostic)
			if err != nil || status != tc.status || out.String() != tc.stdout || diagnostic.String() != tc.stderr {
				t.Fatalf("status %d, error %v\nstdout %q\nstderr %q\nwant status %d\nstdout %q\nstderr %q", status, err, out.String(), diagnostic.String(), tc.status, tc.stdout, tc.stderr)
			}
			waitForGoroutines(t, before)
		})
	}
}

// waitForGoroutines fails if the pipeline left goroutines behind. A stage's
// goroutine hands control back as its last act, and may take a moment more
// to exit.
func waitForGoroutines(t *testing.T, before int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before {
		if time.Now().After(deadline) {
			stacks := make([]byte, 1<<16)
			t.Fatalf("%d goroutines before the script and %d after it:\n%s", before, runtime.NumGoroutine(), stacks[:runtime.Stack(stacks, true)])
		}
		time.Sleep(time.Millisecond)
	}
}

// A script takes the same steps on every run, and a short writer costs what
// it did before pipelines streamed.
func TestStreamingPipelineStepsAreDeterministic(t *testing.T) {
	steps := func(script string) int {
		t.Helper()
		// The smallest budget the script completes in.
		low, high := 1, 4096
		for low < high {
			engine := New()
			engine.MaxSteps = (low + high) / 2
			var out, diagnostic bytes.Buffer
			_, err := engine.Run(t.Context(), syntaxWorkspace(t), script, &out, &diagnostic)
			if errors.Is(err, ErrExecutionLimit) {
				low = engine.MaxSteps + 1
			} else if err != nil {
				t.Fatal(err)
			} else {
				high = engine.MaxSteps
			}
		}
		return low
	}
	for script, want := range map[string]int{
		`echo a | cat | cat`: 3,
		// The loop writes one line, runs out its time slice of steps while
		// head has not had a turn, and is ended at its next write.
		`while :; do echo y; done | head -n 1`: 2 + pipeSliceSteps + 3,
	} {
		first := steps(script)
		if first > want {
			t.Errorf("%q took %d steps, want at most %d", script, first, want)
		}
		for range 3 {
			if again := steps(script); again != first {
				t.Fatalf("%q took %d steps and then %d", script, first, again)
			}
		}
	}
}

func TestStreamingPipelineFlush(t *testing.T) {
	for _, tc := range []struct {
		script, stdout string
		pages          int
	}{
		// The reader has what it wants after one page.
		{`pages 50 | head -n 1`, "page 1\n", 1},
		{`set -o pipefail; pages 50 | head -n 3; echo $?`, "page 1\npage 2\npage 3\n141\n", 3},
		{`{ pages 50; } | { relay | head -n 2; }`, "page 1\npage 2\n", 3},
		{`{ pages 50 | relay; } | head -n 2`, "page 1\npage 2\n", 3},
		{`pages 50 | relay | relay | head -n 1`, "page 1\n", 3},
		// A reader that wants everything gets it.
		{`pages 50 | wc -l`, "50\n", 50},
		{`pages 50 | tail -n 1`, "page 50\n", 50},
		// Flush is nothing without a pipe, and into a file or a substitution.
		{`pages 3`, "page 1\npage 2\npage 3\n", 3},
		{`pages 3 > f; cat f`, "page 1\npage 2\npage 3\n", 3},
		{`echo $(pages 3)`, "page 1 page 2 page 3\n", 3},
	} {
		var pages int
		var out, diagnostic bytes.Buffer
		status, err := pipeEngine(&pages).Run(t.Context(), syntaxWorkspace(t), tc.script, &out, &diagnostic)
		if err != nil || status != 0 || out.String() != tc.stdout || diagnostic.Len() != 0 || pages != tc.pages {
			t.Errorf("%q: status %d, error %v, stdout %q, stderr %q, %d pages; want %q and %d pages", tc.script, status, err, out.String(), diagnostic.String(), pages, tc.stdout, tc.pages)
		}
	}
}

// historyProvider counts the history requests of git log.
type historyProvider struct {
	scm.Provider
	requests []int
}

func (p *historyProvider) Log(ctx context.Context, repo, commit string, limit int) ([]scm.Commit, error) {
	p.requests = append(p.requests, limit)
	return p.Provider.Log(ctx, repo, commit, limit)
}

// git log | head asks the provider for one page of history, not all of it.
func TestGitLogStopsPagingWhenItsReaderIsDone(t *testing.T) {
	ctx := t.Context()
	memory := scm.NewMemory()
	tip, err := memory.Seed("repo", "main", map[string][]byte{"file": []byte("0\n")})
	if err != nil {
		t.Fatal(err)
	}
	const commits = 1000
	for i := 1; i < commits; i++ {
		tip, err = memory.Publish(ctx, "repo", "main", tip, []scm.Change{{Path: "file", Data: fmt.Appendf(nil, "%d\n", i)}}, fmt.Sprintf("change %d", i))
		if err != nil {
			t.Fatal(err)
		}
	}
	provider := &historyProvider{Provider: memory}
	state := vfs.NewState()
	state.Mounts["/repo"] = vfs.Mount{Provider: "test", Repository: "repo", Commit: tip, Branch: "main"}
	state.Cwd = "/repo"
	workspace, err := vfs.Open(state, map[string]scm.Provider{"test": provider})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		script   string
		lines    int
		requests []int
	}{
		{`git log --oneline | head -n 3`, 3, []int{65}},
		{`git log | head -n 3`, 3, []int{65}},
		{`git log --oneline | head -n 20 | tail -n 1`, 1, []int{65}},
		{`git log --oneline | sed -n 100p`, 1, []int{65, 129, 257, 513, 1025}},
		{`git log --oneline | wc -l`, 1, []int{65, 129, 257, 513, 1025}},
		{`git log --oneline -n 3`, 3, []int{3}},
		// The writer has status 141 only if it had more to print.
		{`set -o pipefail; git log --oneline | head -n 64 | tail -n 1; test $? = 141 && echo ended`, 2, []int{65}},
	} {
		provider.requests = nil
		var out, diagnostic bytes.Buffer
		status, err := New().Run(ctx, workspace, tc.script, &out, &diagnostic)
		if err != nil || status != 0 || diagnostic.Len() != 0 || strings.Count(out.String(), "\n") != tc.lines {
			t.Fatalf("%q: status %d, error %v, stdout %q, stderr %q", tc.script, status, err, out.String(), diagnostic.String())
		}
		if fmt.Sprint(provider.requests) != fmt.Sprint(tc.requests) {
			t.Errorf("%q requested history %v, want %v", tc.script, provider.requests, tc.requests)
		}
	}
}

func TestStreamingPipelineLimits(t *testing.T) {
	t.Run("bytes through a pipe", func(t *testing.T) {
		// More than the limit may pass through no pipe, and the reader
		// has printed what it got until then.
		engine := New()
		engine.MaxIntermediateBytes = 200_000
		var out, diagnostic bytes.Buffer
		status, err := engine.Run(t.Context(), syntaxWorkspace(t), `seq 1 100000 | cat; echo unreachable`, &out, &diagnostic)
		if status != 1 || !errors.Is(err, ErrIntermediateLimit) || !strings.HasPrefix(out.String(), "1\n2\n") || out.Len() > 200_000 || strings.Contains(out.String(), "unreachable") {
			t.Fatalf("status %d, error %v, %d bytes of output", status, err, out.Len())
		}
		// A reader that stops early never needs them.
		out.Reset()
		status, err = engine.Run(t.Context(), syntaxWorkspace(t), `seq 1 100000 | head -n 2`, &out, &diagnostic)
		if status != 0 || err != nil || out.String() != "1\n2\n" {
			t.Fatalf("status %d, error %v, stdout %q", status, err, out.String())
		}
	})
	t.Run("a limit below the pipe size", func(t *testing.T) {
		// The writer fails before its reader starts, as when stages ran
		// one after another.
		engine := New()
		engine.MaxIntermediateBytes = 16
		var out, diagnostic bytes.Buffer
		status, err := engine.Run(t.Context(), syntaxWorkspace(t), `seq 1 100 | head -n 1`, &out, &diagnostic)
		if status != 1 || !errors.Is(err, ErrIntermediateLimit) || out.Len() != 0 {
			t.Fatalf("status %d, error %v, stdout %q", status, err, out.String())
		}
	})
	t.Run("steps", func(t *testing.T) {
		// A stage that runs out of steps stops the others, which print
		// nothing more.
		engine := New()
		engine.MaxSteps = 200
		var out, diagnostic bytes.Buffer
		before := runtime.NumGoroutine()
		status, err := engine.Run(t.Context(), syntaxWorkspace(t), `seq 1 100000 | { while read n; do :; done; echo unreachable; } | { wc -l; echo unreachable; }; echo unreachable`, &out, &diagnostic)
		if status != 1 || !errors.Is(err, ErrExecutionLimit) || out.Len() != 0 || diagnostic.Len() != 0 {
			t.Fatalf("status %d, error %v, stdout %q, stderr %q", status, err, out.String(), diagnostic.String())
		}
		waitForGoroutines(t, before)
	})
	t.Run("steps in an inner pipeline", func(t *testing.T) {
		// The inner relay waits on the outer pipe when the loop beside it
		// runs out of steps. It ends too, though the outer pipeline has
		// not stopped yet.
		for _, script := range []string{
			`seq 1 100000 | { relay | while read n; do :; done; echo unreachable; }; echo unreachable`,
			`seq 1 100000 | { relay | { relay | while read n; do :; done; }; echo unreachable; } | relay`,
			`seq 1 100000 | relay | { while read n; do echo $n; done | relay; } | { relay | relay >/dev/null; }`,
		} {
			engine := pipeEngine(new(int))
			engine.MaxSteps = 300
			var out, diagnostic bytes.Buffer
			before := runtime.NumGoroutine()
			status, err := engine.Run(t.Context(), syntaxWorkspace(t), script, &out, &diagnostic)
			if status != 1 || !errors.Is(err, ErrExecutionLimit) || out.Len() != 0 || diagnostic.Len() != 0 {
				t.Fatalf("%q: status %d, error %v, stdout %q, stderr %q", script, status, err, out.String(), diagnostic.String())
			}
			waitForGoroutines(t, before)
		}
	})
	t.Run("live stages", func(t *testing.T) {
		// The first stage flushes each page, so every relay has started
		// and waits for more when the last stage starts.
		script := func(stages int) string {
			return "pages 3" + strings.Repeat(" | relay", stages-2) + " | { read first; echo $first; }"
		}
		engine := pipeEngine(new(int))
		var out, diagnostic bytes.Buffer
		before := runtime.NumGoroutine()
		status, err := engine.Run(t.Context(), syntaxWorkspace(t), script(maxLiveStages), &out, &diagnostic)
		if status != 0 || err != nil || out.String() != "page 1\n" {
			t.Fatalf("%d stages: status %d, error %v, stdout %q, stderr %q", maxLiveStages, status, err, out.String(), diagnostic.String())
		}
		out.Reset()
		status, err = engine.Run(t.Context(), syntaxWorkspace(t), script(maxLiveStages+1), &out, &diagnostic)
		if status != 1 || !errors.Is(err, ErrExecutionLimit) || !strings.Contains(err.Error(), "pipeline stages") || out.Len() != 0 {
			t.Fatalf("%d stages: status %d, error %v, stdout %q", maxLiveStages+1, status, err, out.String())
		}
		waitForGoroutines(t, before)
		// Stages that finish make room: a long pipeline of short stages runs.
		out.Reset()
		status, err = engine.Run(t.Context(), syntaxWorkspace(t), "echo through"+strings.Repeat(" | relay", 1000), &out, &diagnostic)
		if status != 0 || err != nil || out.String() != "through\n" {
			t.Fatalf("1000 short stages: status %d, error %v, stdout %q", status, err, out.String())
		}
	})
	t.Run("pipe memory", func(t *testing.T) {
		// The pipes of one pipeline share the intermediate limit.
		r := &runner{limit: 1 << 20, budget: &stepBudget{limit: 10}, fsys: syntaxWorkspace(t)}
		for stages, want := range map[int]int{2: pipeCapacity, 17: pipeCapacity, 18: (1 << 20) / 17, 1025: 1024} {
			if got := r.pipeCapacity(stages); got != want {
				t.Errorf("capacity of each pipe between %d stages = %d, want %d", stages, got, want)
			}
		}
	})
}

func TestStreamingPipelineCancellation(t *testing.T) {
	// The writer waits on a full pipe while the reader waits for the
	// context: both end when it is cancelled.
	engine := pipeEngine(new(int))
	started := make(chan struct{})
	engine.Commands["wait"] = func(ctx context.Context, _ *Call) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-started
		cancel()
	}()
	before := runtime.NumGoroutine()
	var out, diagnostic bytes.Buffer
	status, err := engine.Run(ctx, syntaxWorkspace(t), `seq 1 1000000 | relay | { wait; echo unreachable; }; echo unreachable`, &out, &diagnostic)
	if status != 1 || !errors.Is(err, context.Canceled) || out.Len() != 0 || diagnostic.Len() != 0 {
		t.Fatalf("status %d, error %v, stdout %q, stderr %q", status, err, out.String(), diagnostic.String())
	}
	waitForGoroutines(t, before-1)

	// The deadline of the script reaches stages that wait on pipes too.
	engine = pipeEngine(new(int))
	engine.MaxDuration = 50 * time.Millisecond
	engine.Commands["wait"] = func(ctx context.Context, _ *Call) error {
		<-ctx.Done()
		return ctx.Err()
	}
	before = runtime.NumGoroutine()
	status, err = engine.Run(t.Context(), syntaxWorkspace(t), `seq 1 1000000 | relay | wait | relay`, &out, &diagnostic)
	if status != 1 || !errors.Is(err, ErrExecutionLimit) || !strings.Contains(err.Error(), "deadline") || out.Len() != 0 {
		t.Fatalf("status %d, error %v, stdout %q", status, err, out.String())
	}
	waitForGoroutines(t, before)
}

// A failing output writer stops the script, and the other stages end without
// a diagnostic of their own.
func TestStreamingPipelineOutputFailure(t *testing.T) {
	failed := errors.New("output closed")
	writes := 0
	out := seqTestWriter(func(data []byte) (int, error) {
		if writes++; writes > 1 {
			return 0, failed
		}
		return len(data), nil
	})
	var diagnostic bytes.Buffer
	before := runtime.NumGoroutine()
	status, err := pipeEngine(new(int)).Run(t.Context(), syntaxWorkspace(t), `seq 1 1000000 | relay | relay; echo unreachable`, out, &diagnostic)
	// The stage that wrote to the output reports it, as a single command would.
	if status != 1 || !errors.Is(err, failed) || diagnostic.String() != "relay: output closed\n" {
		t.Fatalf("status %d, error %v, stderr %q", status, err, diagnostic.String())
	}
	waitForGoroutines(t, before)
}

// A panic in a stage reaches the caller of Run, after the other stages ended.
func TestStreamingPipelinePanic(t *testing.T) {
	engine := pipeEngine(new(int))
	engine.Commands["explode"] = func(_ context.Context, c *Call) error {
		if _, err := c.Stdin.Read(make([]byte, 1)); err != nil {
			return err
		}
		panic("exploded")
	}
	before := runtime.NumGoroutine()
	func() {
		defer func() {
			if value := recover(); value == nil || !strings.Contains(fmt.Sprint(value), "exploded") {
				t.Errorf("recovered %v, want the stage's panic", value)
			}
		}()
		var out, diagnostic bytes.Buffer
		_, _ = engine.Run(t.Context(), syntaxWorkspace(t), `seq 1 1000000 | relay | explode | relay`, &out, &diagnostic)
		t.Error("Run returned after a stage panicked")
	}()
	waitForGoroutines(t, before)
}

// The commands that end their stage on a failed write are the shell's own.
func TestPipeBuiltinsCoverShellBuiltins(t *testing.T) {
	for name := range builtinCommands() {
		if !pipeBuiltins[name] {
			t.Errorf("builtin %q is missing from pipeBuiltins", name)
		}
	}
}

// Pipelines built at random from stages that pass their input on unchanged
// deliver every line in order, stop when the reader does, and do the same
// on a second run.
func TestStreamingPipelineShapes(t *testing.T) {
	random := rand.New(rand.NewPCG(28, 1))
	var filter func(depth int) string
	filter = func(depth int) string {
		choice := random.IntN(7)
		if depth >= 3 {
			choice = random.IntN(3)
		}
		switch choice {
		case 0:
			return "relay"
		case 1:
			return "cat"
		case 2:
			return `{ read first; echo "$first"; relay; }`
		case 3:
			return "{ " + filter(depth+1) + " | " + filter(depth+1) + "; }"
		case 4:
			return "{ " + filter(depth+1) + "; }"
		case 5:
			return `{ x=$(` + filter(depth+1) + `; echo .); printf %s "${x%.}"; }`
		default:
			return "{ pass() { " + filter(depth+1) + "; }; pass; }"
		}
	}
	for range 50 {
		lines := []int{1, 10, 5000, 20000, 40000}[random.IntN(5)]
		script := fmt.Sprintf("seq 1 %d", lines)
		for range 1 + random.IntN(4) {
			script += " | " + filter(0)
		}
		var want string
		switch random.IntN(3) {
		case 0:
			script += " | wc -l"
			want = fmt.Sprintf("%d\n", lines)
		case 1:
			script += " | tail -n 1"
			want = fmt.Sprintf("%d\n", lines)
		default:
			count := 1 + random.IntN(3)
			script += fmt.Sprintf(" | head -n %d", count)
			for i := 1; i <= min(count, lines); i++ {
				want += fmt.Sprintf("%d\n", i)
			}
		}
		script = "set -o pipefail; " + script + "; echo $?"
		var first string
		for attempt := range 2 {
			var out, diagnostic bytes.Buffer
			before := runtime.NumGoroutine()
			status, err := pipeEngine(new(int)).Run(t.Context(), syntaxWorkspace(t), script, &out, &diagnostic)
			if err != nil || status != 0 || diagnostic.Len() != 0 || !strings.HasPrefix(out.String(), want) {
				t.Fatalf("%s\nstatus %d, error %v, stderr %q\nstdout %.80q\nwant   %.80q and a status", script, status, err, diagnostic.String(), out.String(), want)
			}
			if code := strings.TrimPrefix(out.String(), want); code != "0\n" && code != "141\n" {
				t.Fatalf("%s\nended with status %q", script, code)
			}
			if attempt == 0 {
				first = out.String()
			} else if out.String() != first {
				t.Fatalf("%s\nprinted %q and then %q", script, first, out.String())
			}
			waitForGoroutines(t, before)
		}
	}
}

// A history that ends where a page does leaves git log nothing to print, so
// a reader that has left does not end it.
func TestGitLogIntoHeadAtTheEndOfHistory(t *testing.T) {
	ctx := t.Context()
	memory := scm.NewMemory()
	tip, err := memory.Seed("repo", "main", map[string][]byte{"file": []byte("0\n")})
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < gitLogPage; i++ {
		tip, err = memory.Publish(ctx, "repo", "main", tip, []scm.Change{{Path: "file", Data: fmt.Appendf(nil, "%d\n", i)}}, fmt.Sprintf("change %d", i))
		if err != nil {
			t.Fatal(err)
		}
	}
	state := vfs.NewState()
	state.Mounts["/repo"] = vfs.Mount{Provider: "test", Repository: "repo", Commit: tip, Branch: "main"}
	state.Cwd = "/repo"
	workspace, err := vfs.Open(state, map[string]scm.Provider{"test": memory})
	if err != nil {
		t.Fatal(err)
	}
	var out, diagnostic bytes.Buffer
	script := fmt.Sprintf(`set -e -o pipefail; git log --oneline | head -n %d | wc -l; echo "status $?"`, gitLogPage)
	status, err := New().Run(ctx, workspace, script, &out, &diagnostic)
	if want := fmt.Sprintf("%d\nstatus 0\n", gitLogPage); err != nil || status != 0 || out.String() != want || diagnostic.Len() != 0 {
		t.Fatalf("status %d, error %v, stdout %q, stderr %q", status, err, out.String(), diagnostic.String())
	}
}

// When a stage reaches a limit, the other stages end where they are: they
// run no further command, print nothing more, and report nothing, whatever
// their commands do with the error they get.
func TestStoppedPipelineStagesEnd(t *testing.T) {
	failed := errors.New("output closed")
	for _, tc := range []struct {
		name, script        string
		steps, intermediate int
		output              io.Writer
		want                error
		stderr              string
	}{
		{name: "grep after the byte limit", script: `seq 1 100000 | { grep -c 5; echo leaked > marker; }; echo after`, intermediate: 200_000, want: ErrIntermediateLimit},
		{name: "rg after the byte limit", script: `seq 1 100000 | { rg -c 5; echo leaked > marker; }; echo after`, intermediate: 200_000, want: ErrIntermediateLimit},
		{name: "sort after the byte limit", script: `seq 1 100000 | { sort; echo leaked > marker; }; echo after`, intermediate: 200_000, want: ErrIntermediateLimit},
		{name: "a command that reports the error itself", script: `seq 1 100000 | { loud; echo leaked > marker; }; echo after`, intermediate: 200_000, want: ErrIntermediateLimit},
		{name: "grep after the step limit", script: `seq 1 100000 | while read n; do echo $n; done | grep -c 1`, steps: 500, want: ErrExecutionLimit},
		{name: "a loop after the byte limit", script: `{ seq 1 100000 | { head -n 8000 > /dev/null; echo started; i=0; while [ $i -lt 5000 ]; do i=$((i+1)); echo $i > progress; done; echo leaked > marker; }; } | cat`, intermediate: 100_000, want: ErrIntermediateLimit},
		{name: "sort after the output failed", script: `while :; do echo y; done | { head -n 1; sort > /dev/null; echo leaked > marker; } | relay`,
			output: seqTestWriter(func([]byte) (int, error) { return 0, failed }), want: failed, stderr: "relay: output closed\n"},
		{name: "a loop after the output failed", script: `{ echo first; i=0; while [ $i -lt 5000 ]; do i=$((i+1)); echo $i > progress; echo $i; done; echo leaked > marker; } | relay`,
			output: seqTestWriter(func([]byte) (int, error) { return 0, failed }), want: failed, stderr: "relay: output closed\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := pipeEngine(new(int))
			engine.MaxSteps, engine.MaxIntermediateBytes = tc.steps, tc.intermediate
			// loud reads its input and reports any failure itself, as a
			// host command may.
			engine.Commands["loud"] = func(ctx context.Context, c *Call) error {
				if _, err := io.Copy(io.Discard, c.Stdin); err != nil {
					fmt.Fprintf(c.Stderr, "loud: %v\n", err)
					return Exit(1)
				}
				return nil
			}
			workspace := syntaxWorkspace(t)
			var out, diagnostic bytes.Buffer
			output := tc.output
			if output == nil {
				output = &out
			}
			before := runtime.NumGoroutine()
			status, err := engine.Run(t.Context(), workspace, tc.script, output, &diagnostic)
			if status != 1 || !errors.Is(err, tc.want) || diagnostic.String() != tc.stderr || strings.Contains(out.String(), "after") {
				t.Fatalf("status %d, error %v, stdout %.40q, stderr %q", status, err, out.String(), diagnostic.String())
			}
			if _, err := workspace.ReadFile(t.Context(), "marker"); err == nil {
				t.Error("a command ran in a stage after the pipeline had stopped")
			}
			if progress, err := workspace.ReadFile(t.Context(), "progress"); err == nil && strings.TrimSpace(string(progress)) == "5000" {
				t.Error("a loop ran to its end after the pipeline had stopped")
			}
			waitForGoroutines(t, before)
		})
	}
}

// A stage that waits for a remote service when the pipeline stops has its
// context cancelled, so a command that ignores a failed write still ends.
func TestStoppedPipelineCancelsStageContexts(t *testing.T) {
	engine := pipeEngine(new(int))
	engine.MaxIntermediateBytes = 200_000
	var cancelled bool
	engine.Commands["stubborn"] = func(ctx context.Context, c *Call) error {
		_, _ = io.Copy(io.Discard, c.Stdin)
		cancelled = ctx.Err() != nil
		return nil
	}
	var out, diagnostic bytes.Buffer
	status, err := engine.Run(t.Context(), syntaxWorkspace(t), `seq 1 100000 | stubborn`, &out, &diagnostic)
	if status != 1 || !errors.Is(err, ErrIntermediateLimit) || !cancelled || diagnostic.Len() != 0 {
		t.Fatalf("status %d, error %v, context cancelled %v, stderr %q", status, err, cancelled, diagnostic.String())
	}
}

// A panic in a stage reaches the caller with its own value.
func TestStreamingPipelinePanicValue(t *testing.T) {
	type marker struct{ reason string }
	engine := pipeEngine(new(int))
	engine.Commands["explode"] = func(context.Context, *Call) error { panic(marker{"exploded"}) }
	defer func() {
		if value, ok := recover().(marker); !ok || value.reason != "exploded" {
			t.Errorf("recovered %v, want the stage's panic value", value)
		}
	}()
	var out, diagnostic bytes.Buffer
	_, _ = engine.Run(t.Context(), syntaxWorkspace(t), `echo x | { echo y | explode; } | relay`, &out, &diagnostic)
	t.Error("Run returned after a stage panicked")
}
