package agentfs_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/session"
	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/vfs"
)

func integrationWorker(store *session.Memory) *agentfs.Service {
	return &agentfs.Service{
		Heads: store, Attachments: store, Shell: shell.New(),
		MaxOutputBytes: agentfs.MinMaxOutputBytes,
	}
}

func execRequest(t *testing.T, worker *agentfs.Service, scope session.Scope, key string, req agentfs.Request) agentfs.Result {
	t.Helper()
	result, err := worker.Exec(context.Background(), scope, key, req)
	if err != nil {
		t.Fatalf("Exec(%q, %+v): %v", key, req, err)
	}
	return result
}

func execOK(t *testing.T, worker *agentfs.Service, scope session.Scope, key, script string) string {
	t.Helper()
	result := execRequest(t, worker, scope, key, agentfs.Request{Command: script})
	if result.ExitCode != 0 || result.HasMore {
		t.Fatalf("Exec(%q): unexpected exit status or incomplete output: %+v", key, result)
	}
	return result.Output
}

func TestWorkersRestoreSessionSnapshot(t *testing.T) {
	store := session.NewMemory()
	scope := session.Scope{OwnerID: 1, SessionID: 1}
	writer, reader := integrationWorker(store), integrationWorker(store)
	writer.InitialState = func(context.Context, session.Scope) (*vfs.State, error) {
		state := vfs.NewState()
		state.Env["GREETING"] = "hello"
		return state, nil
	}

	script := "mkdir -p /work/project && cd /work/project && echo original > file && false && echo skipped > file"
	failed := execRequest(t, writer, scope, "write", agentfs.Request{Command: script})
	if failed.ExitCode != 1 {
		t.Fatalf("exit status = %d, want 1", failed.ExitCode)
	}
	got := execOK(t, reader, scope, "read", `pwd; echo "$GREETING"; cat file`)
	if want := "/work/project\nhello\noriginal\n"; got != want {
		t.Fatalf("restored session output = %q, want %q", got, want)
	}
}

func TestWorkersRestoreShellFunctionsFromLegacySnapshot(t *testing.T) {
	for _, version := range []int{1, 2, 3} {
		t.Run(fmt.Sprintf("version %d", version), func(t *testing.T) {
			workersRestoreShellFunctionsFromLegacySnapshot(t, version)
		})
	}
}

func workersRestoreShellFunctionsFromLegacySnapshot(t *testing.T, version int) {
	t.Helper()
	store := session.NewMemory()
	scope := session.Scope{OwnerID: 1, SessionID: 10}
	ctx := t.Context()
	// A snapshot written by an older worker with function persistence.
	legacyData, err := json.Marshal(struct {
		Version   int               `json:"version"`
		Cwd       string            `json:"cwd"`
		Env       map[string]string `json:"env"`
		Functions map[string][]byte `json:"functions"`
	}{version, "/", map[string]string{"GREETING": "hello"}, map[string][]byte{
		"saved": []byte(`saved() { echo "$GREETING"; }`),
	}})
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := store.Put(ctx, scope, session.StateKind, legacyData)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Apply(ctx, scope, "legacy", "legacy", func(uint64) (uint64, []byte, error) {
		return legacy, nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	writer, reader := integrationWorker(store), integrationWorker(store)
	if got := execOK(t, writer, scope, "migrate", "saved; pwd"); got != "hello\n/\n" {
		t.Fatalf("legacy session output = %q", got)
	}
	var migratedHead uint64
	_, err = store.Apply(ctx, scope, "inspect-migration", "inspect-migration", func(head uint64) (uint64, []byte, error) {
		migratedHead = head
		return head, nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if migratedHead == legacy {
		t.Fatal("read-only command did not advance the legacy snapshot head")
	}

	const definition = `emit() { cat <<BODY; } > "$1"; echo defined
value=$2
BODY
`
	if got := execOK(t, writer, scope, "define", definition); got != "defined\n" {
		t.Fatalf("definition output = %q", got)
	}
	if got := execOK(t, reader, scope, "invoke", `saved; emit /out "hello world"; cat /out`); got != "hello\nvalue=hello world\n" {
		t.Fatalf("restored function output = %q", got)
	}
	// A version-3 worker accepts versions 1 through 3. It must reject version 4
	// before it can run a command or rewrite the head without detached labels.
	legacyVersionError := errors.New("unsupported session version")
	var currentHead uint64
	_, err = store.Apply(ctx, scope, "legacy-write", "legacy-write", func(head uint64) (uint64, []byte, error) {
		currentHead = head
		data, err := store.Get(ctx, scope, session.StateKind, head, agentfs.DefaultMaxStateBytes)
		if err != nil {
			return 0, nil, err
		}
		var state vfs.State
		if err := json.Unmarshal(data, &state); err != nil {
			return 0, nil, err
		}
		if state.Modified["/out"] <= 0 {
			return 0, nil, errors.New("current worker did not save virtual modification times")
		}
		if state.Version < 1 || state.Version > 3 {
			return 0, nil, legacyVersionError
		}
		return legacy, nil, nil
	})
	if !errors.Is(err, legacyVersionError) {
		t.Fatalf("legacy worker was not refused: %v", err)
	}
	_, err = store.Apply(ctx, scope, "inspect-legacy-attempt", "inspect-legacy-attempt", func(head uint64) (uint64, []byte, error) {
		if head != currentHead {
			return 0, nil, fmt.Errorf("legacy worker changed the head from %d to %d", currentHead, head)
		}
		return head, nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	other := session.Scope{OwnerID: scope.OwnerID, SessionID: scope.SessionID + 1}
	missing := execRequest(t, reader, other, "invoke", agentfs.Request{Command: "emit /out hello"})
	if missing.ExitCode != 127 || !strings.Contains(missing.Output, "emit: command not found") {
		t.Fatalf("function visible in a different session: %+v", missing)
	}
}

func TestWorkerRevalidatesSavedShellFunction(t *testing.T) {
	for _, tc := range []struct {
		name, source string
	}{
		{"mismatched name", "other() { echo invoked > /unexpected; }"},
		{"multiple commands", "saved() { echo invoked > /unexpected; }; echo loaded > /unexpected"},
		{"unsupported syntax", "saved() { echo invoked > /unexpected; true & }"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := session.NewMemory()
			worker := integrationWorker(store)
			worker.InitialState = func(context.Context, session.Scope) (*vfs.State, error) {
				state := vfs.NewState()
				state.Functions["saved"] = []byte(tc.source)
				return state, nil
			}
			scope := session.Scope{OwnerID: 1, SessionID: 1}
			got := execRequest(t, worker, scope, "invoke", agentfs.Request{Command: "saved"})
			if got.ExitCode == 0 || !strings.Contains(got.Output, "invalid saved function") {
				t.Fatalf("invalid function result: %+v", got)
			}
			if got := execOK(t, worker, scope, "check", "ls"); got != "" {
				t.Fatalf("invalid function source executed: %q", got)
			}
		})
	}
}

func TestWorkersReadOutputWithoutExecutingAgain(t *testing.T) {
	store := session.NewMemory()
	scope := session.Scope{OwnerID: 1, SessionID: 2}
	writer, reader := integrationWorker(store), integrationWorker(store)
	line := strings.Repeat("<&", 500)
	command := "echo ran >> /runs; echo '" + line + "'; unknown-command; echo done"
	first := execRequest(t, writer, scope, "execute", agentfs.Request{Command: command})
	const unknownDiagnostic = "unknown-command: command not found (use help to list available commands)\n"
	combined := line + "\n" + unknownDiagnostic + "done\n"
	encoded, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	if first.ExitCode != 0 || first.OutputID == "" || !first.HasMore || first.Stream != "combined" ||
		first.TotalBytes != int64(len(combined)) || first.CapturedBytes != first.TotalBytes || first.DiscardedBytes != 0 ||
		first.Offset != 0 || first.NextOffset <= 0 || first.NextOffset >= int64(len(line)) ||
		first.Output != combined[:first.NextOffset] || len(encoded) > writer.MaxOutputBytes {
		t.Fatalf("invalid initial output page (%d JSON bytes): %+v", len(encoded), first)
	}

	for _, test := range []struct {
		name   string
		opts   agentfs.OutputOptions
		offset int64
		output string
		more   bool
	}{
		{"next-page", agentfs.OutputOptions{Offset: first.NextOffset, Limit: 4}, first.NextOffset, combined[first.NextOffset : first.NextOffset+4], true},
		{"tail", agentfs.OutputOptions{Tail: true, Limit: 5}, int64(len(combined) - 5), "done\n", false},
		{"stderr", agentfs.OutputOptions{Stream: "stderr"}, 0, unknownDiagnostic, false},
		{"stdout", agentfs.OutputOptions{Stream: "stdout", Offset: int64(len(line) + 1)}, int64(len(line) + 1), "done\n", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := execRequest(t, reader, scope, test.name, agentfs.Request{OutputID: first.OutputID, OutputOptions: test.opts})
			if result.ExitCode != first.ExitCode || result.OutputID != first.OutputID ||
				result.Offset != test.offset || result.NextOffset != test.offset+int64(len(test.output)) ||
				result.Output != test.output || result.HasMore != test.more {
				t.Fatalf("output page = %+v, want %q at byte %d, has more %t", result, test.output, test.offset, test.more)
			}
		})
	}

	for _, other := range []session.Scope{
		{OwnerID: scope.OwnerID, SessionID: scope.SessionID + 1},
		{OwnerID: scope.OwnerID + 1, SessionID: scope.SessionID},
	} {
		result, err := reader.Exec(context.Background(), other, "foreign-output", agentfs.Request{OutputID: first.OutputID})
		if err == nil || result.Output != "" {
			t.Fatalf("scope %+v could access output from %+v: %+v, %v", other, scope, result, err)
		}
	}
	if got := execOK(t, reader, scope, "verify-once", "cat /runs"); got != "ran\n" {
		t.Fatalf("execution marker = %q, want exactly one run", got)
	}
}

func TestConcurrentWorkersPreserveWritesAndReplayReceipts(t *testing.T) {
	store := session.NewMemory()
	scope := session.Scope{OwnerID: 1, SessionID: 4}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	const differentWrites = 6
	type response struct {
		key    string
		result agentfs.Result
		err    error
	}
	start := make(chan struct{})
	responses := make(chan response, differentWrites+2)
	submit := func(key, command string) {
		worker := integrationWorker(store)
		go func() {
			<-start
			result, err := worker.Exec(ctx, scope, key, agentfs.Request{Command: command})
			responses <- response{key, result, err}
		}()
	}
	var expected strings.Builder
	for i := range differentWrites {
		marker := fmt.Sprintf("marker-%d", i)
		submit(marker, "echo "+marker+" >> /writes")
		fmt.Fprintln(&expected, marker)
	}
	const duplicateCommand = "echo replay >> /writes; echo receipt"
	submit("duplicate", duplicateCommand)
	submit("duplicate", duplicateCommand)
	close(start)

	var receipt agentfs.Result
	for range differentWrites + 2 {
		var r response
		select {
		case r = <-responses:
		case <-ctx.Done():
			t.Fatalf("waiting for concurrent workers: %v", ctx.Err())
		}
		if r.err != nil || r.result.ExitCode != 0 {
			t.Fatalf("concurrent Exec(%q) = %+v, %v", r.key, r.result, r.err)
		}
		if r.key != "duplicate" {
			continue
		}
		if r.result.OutputID == "" || r.result.Output != "receipt\n" {
			t.Fatalf("invalid receipt: %+v", r.result)
		}
		if receipt.OutputID != "" && r.result != receipt {
			t.Fatalf("duplicate receipt = %+v, want %+v", r.result, receipt)
		}
		receipt = r.result
	}

	worker := integrationWorker(store)
	replay := execRequest(t, worker, scope, "duplicate", agentfs.Request{Command: duplicateCommand})
	if replay != receipt {
		t.Fatalf("later receipt = %+v, want %+v", replay, receipt)
	}
	_, err := worker.Exec(ctx, scope, "duplicate", agentfs.Request{Command: "echo mismatch >> /writes"})
	if !errors.Is(err, session.ErrKeyReuse) {
		t.Fatalf("mismatched receipt: got %v, want %v", err, session.ErrKeyReuse)
	}
	if got, want := execOK(t, worker, scope, "verify-writes", "sort /writes"), expected.String()+"replay\n"; got != want {
		t.Fatalf("persisted writes = %q, want %q", got, want)
	}
}

func TestWorkersEditAndPublishMountedRepository(t *testing.T) {
	ctx := context.Background()
	store := session.NewMemory()
	scope := session.Scope{OwnerID: 2, SessionID: 5}
	provider := scm.NewMemory()
	const repo, branch = "sample/project", "main"
	initial, err := provider.Seed(repo, branch, map[string][]byte{
		"docs/guide.txt": []byte("first line\nfind this marker\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	editor, committer, publisher := integrationWorker(store), integrationWorker(store), integrationWorker(store)
	providers := func(context.Context, session.Scope) (map[string]scm.Provider, error) {
		return map[string]scm.Provider{"memory": provider}, nil
	}
	editor.Providers, committer.Providers, publisher.Providers = providers, providers, providers
	editor.InitialState = func(context.Context, session.Scope) (*vfs.State, error) {
		state := vfs.NewState()
		state.Mounts["/project"] = vfs.Mount{Provider: "memory", Repository: repo, Commit: initial, Branch: branch}
		return state, nil
	}

	search := execOK(t, editor, scope, "search-edit", `cd /project && rg -n marker . && sed -i 's/marker/replacement/' docs/guide.txt`)
	if want := "./docs/guide.txt:2:find this marker\n"; search != want {
		t.Fatalf("search output = %q, want %q", search, want)
	}
	staged := execOK(t, committer, scope, "stage", "git add docs/guide.txt && git status --short")
	if want := "M  docs/guide.txt\n"; staged != want {
		t.Fatalf("staged status = %q, want %q", staged, want)
	}
	commit := execOK(t, publisher, scope, "commit", `git commit -m "Update guide"`)
	if !strings.Contains(commit, "Update guide") {
		t.Fatalf("commit output = %q", commit)
	}
	before, err := provider.Resolve(ctx, repo, branch)
	if err != nil || before != initial {
		t.Fatalf("remote branch after local commit = %q, %v; want %q", before, err, initial)
	}

	execOK(t, committer, scope, "push", "git push")
	published, err := provider.Resolve(ctx, repo, branch)
	if err != nil || published == initial {
		t.Fatalf("remote branch did not advance: %q, %v", published, err)
	}
	data, err := provider.ReadFile(ctx, repo, published, "docs/guide.txt")
	const edited = "first line\nfind this replacement\n"
	if err != nil || string(data) != edited {
		t.Fatalf("published file = %q, %v; want %q", data, err, edited)
	}
	if got := execOK(t, publisher, scope, "verify-clean", "git status --short && cat docs/guide.txt"); got != edited {
		t.Fatalf("reloaded workspace = %q, want %q", got, edited)
	}
}

// Simulate a worker losing its state transaction after the remote accepted
// both commits. A second worker only has the original persisted mount pin.
type interruptedAttachments struct {
	session.Attachments
	interrupt bool
}

func (a *interruptedAttachments) Put(ctx context.Context, scope session.Scope, kind string, data []byte) (uint64, error) {
	if kind == session.OutputKind && a.interrupt {
		a.interrupt = false
		return 0, errors.New("output store interrupted")
	}
	return a.Attachments.Put(ctx, scope, kind, data)
}

func TestRetryAfterPublishAndBeforeReceipt(t *testing.T) {
	ctx := context.Background()
	remote := scm.NewMemory()
	const repo = "acme/service"
	base, err := remote.Seed(repo, "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	store := session.NewMemory()
	worker := integrationWorker(store)
	worker.Attachments = &interruptedAttachments{Attachments: store, interrupt: true}
	worker.Providers = func(context.Context, session.Scope) (map[string]scm.Provider, error) {
		return map[string]scm.Provider{"remote": remote}, nil
	}
	worker.InitialState = func(ctx context.Context, scope session.Scope) (*vfs.State, error) {
		pin, err := remote.Resolve(ctx, repo, "main")
		state := vfs.NewState()
		state.Mounts["/repo"] = vfs.Mount{Repository: repo, Provider: "remote", Branch: "main", Commit: pin}
		return state, err
	}
	scope := session.Scope{OwnerID: 3, SessionID: 7}
	req := agentfs.Request{Command: "cd /repo && echo one > f && git add f && git commit -m first && echo two >> f && git add f && git commit -m second && git push"}
	if _, err := worker.Exec(ctx, scope, "publish", req); err == nil {
		t.Fatal("expected storage interruption")
	}
	tip, err := remote.Resolve(ctx, repo, "main")
	if err != nil || tip == base {
		t.Fatalf("push before interruption: tip %q, error %v", tip, err)
	}

	restarted := integrationWorker(store)
	restarted.Providers = worker.Providers
	result := execRequest(t, restarted, scope, "publish", req)
	if result.ExitCode != 0 {
		t.Fatalf("push recovery: %+v", result)
	}
	tipAfter, err := remote.Resolve(ctx, repo, "main")
	if tipAfter != tip || err != nil {
		t.Fatalf("retry changed remote tip from %s to %s: %v", tip, tipAfter, err)
	}
	if got := execOK(t, restarted, scope, "check", "git status --short && cat f"); got != "one\ntwo\n" {
		t.Fatalf("recovered workspace: %q", got)
	}
}

func TestWorkerReportsResourceLimitsToAgent(t *testing.T) {
	store := session.NewMemory()
	worker := integrationWorker(store)
	worker.MaxStateBytes = 1024
	worker.Shell.MaxIntermediateBytes = 8
	scope := session.Scope{OwnerID: 1, SessionID: 8}
	failed := execRequest(t, worker, scope, "pipe-limit", agentfs.Request{Command: "mkdir /kept; echo long-pipeline | cat"})
	if failed.ExitCode == 0 || !strings.Contains(failed.Output, "buffer limit") {
		t.Fatalf("pipeline limit: %+v", failed)
	}
	if got := execOK(t, worker, scope, "after-pipeline", "cd /kept; pwd"); got != "/kept\n" {
		t.Fatalf("prior successful commands lost: %q", got)
	}

	worker.Shell.MaxIntermediateBytes = 4096
	req := agentfs.Request{Command: "echo " + strings.Repeat("x", 1024) + " > oversize"}
	failed = execRequest(t, worker, scope, "state-limit", req)
	if failed.ExitCode == 0 || !strings.Contains(failed.Output, "snapshot exceeds") {
		t.Fatalf("state limit: %+v", failed)
	}
	if again := execRequest(t, worker, scope, "state-limit", req); again != failed {
		t.Fatalf("failed state update did not replay: %+v", again)
	}
	if got := execOK(t, worker, scope, "after-limit", "pwd; ls"); got != "/kept\n" {
		t.Fatalf("failed state update changed saved state: %q", got)
	}
}

func TestWorkerCommitsAndReplaysShellStepLimit(t *testing.T) {
	store := session.NewMemory()
	writer, reader := integrationWorker(store), integrationWorker(store)
	writer.Shell.MaxSteps = 16
	scope := session.Scope{OwnerID: 1, SessionID: 12}
	req := agentfs.Request{
		Command: "saved() { echo function; }; echo once >> /runs; while :; do :; done || echo recovered; echo continued",
	}
	first := execRequest(t, writer, scope, "limit", req)
	if first.ExitCode != 1 || !strings.Contains(first.Output, "step") ||
		strings.Contains(first.Output, "recovered") || strings.Contains(first.Output, "continued") {
		t.Fatalf("step limit result: %+v", first)
	}
	if replay := execRequest(t, reader, scope, "limit", req); replay != first {
		t.Fatalf("step limit receipt replay = %+v, want %+v", replay, first)
	}
	if got := execOK(t, reader, scope, "check", "saved; cat /runs"); got != "function\nonce\n" {
		t.Fatalf("after step limit and replay: %q", got)
	}
}

func TestWorkerReportsShellDeadline(t *testing.T) {
	store := session.NewMemory()
	worker := integrationWorker(store)
	worker.Shell.MaxDuration = 100 * time.Millisecond
	started := false
	worker.Shell.Commands["hold"] = func(ctx context.Context, _ *shell.Call) error {
		started = true
		<-ctx.Done()
		return ctx.Err()
	}
	scope := session.Scope{OwnerID: 1, SessionID: 13}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	got, err := worker.Exec(ctx, scope, "limit", agentfs.Request{Command: "hold || echo recovered"})
	if err != nil || !started || got.ExitCode != 1 || !strings.Contains(got.Output, "deadline") ||
		strings.Contains(got.Output, "recovered") {
		t.Fatalf("deadline result: %+v, started %t, error %v", got, started, err)
	}
}

func TestWorkerPreservesCallerCancellation(t *testing.T) {
	store := session.NewMemory()
	writer, reader := integrationWorker(store), integrationWorker(store)
	scope := session.Scope{OwnerID: 1, SessionID: 14}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	writer.Shell.Commands["cancel_parent"] = func(ctx context.Context, _ *shell.Call) error {
		cancel()
		return ctx.Err()
	}
	req := agentfs.Request{Command: "echo attempt >> /runs; cancel_parent"}
	if _, err := writer.Exec(ctx, scope, "cancel", req); !errors.Is(err, context.Canceled) {
		t.Fatalf("caller cancellation error = %v", err)
	}
	reader.Shell.Commands["cancel_parent"] = func(context.Context, *shell.Call) error { return nil }
	if got := execRequest(t, reader, scope, "cancel", req); got.ExitCode != 0 {
		t.Fatalf("retry after caller cancellation: %+v", got)
	}
	if got := execOK(t, reader, scope, "check", "cat /runs"); got != "attempt\n" {
		t.Fatalf("canceled attempt leaked into the snapshot: %q", got)
	}
}

func TestDetachedCheckoutPersistsBetweenCalls(t *testing.T) {
	ctx := context.Background()
	remote := scm.NewMemory()
	const repo = "acme/service"
	base, err := remote.Seed(repo, "main", map[string][]byte{"f": []byte("one\n")})
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.CreateTag(repo, "v1.0", base); err != nil {
		t.Fatal(err)
	}
	if _, err := remote.Publish(ctx, repo, "main", base, []scm.Change{{Path: "f", Data: []byte("two\n")}}, "second"); err != nil {
		t.Fatal(err)
	}
	store := session.NewMemory()
	writer, reader := integrationWorker(store), integrationWorker(store)
	writer.Providers = func(context.Context, session.Scope) (map[string]scm.Provider, error) {
		return map[string]scm.Provider{"remote": remote}, nil
	}
	reader.Providers = writer.Providers
	writer.InitialState = func(ctx context.Context, scope session.Scope) (*vfs.State, error) {
		pin, err := remote.Resolve(ctx, repo, "main")
		state := vfs.NewState()
		state.Mounts["/repo"] = vfs.Mount{Repository: repo, Provider: "remote", Branch: "main", Commit: pin}
		state.Cwd = "/repo"
		return state, err
	}
	scope := session.Scope{OwnerID: 4, SessionID: 1}
	if got := execOK(t, writer, scope, "tags", "git tag -l 'v*' && git checkout -q v1.0"); got != "v1.0\n" {
		t.Fatalf("tag listing and checkout output = %q", got)
	}
	if got := execOK(t, reader, scope, "status", "git status && cat f"); got != "HEAD detached at v1.0\nnothing to commit, working tree clean\none\n" {
		t.Fatalf("restored detached status = %q", got)
	}
	if got := execOK(t, writer, scope, "return", "git checkout -q main && git status --short && cat f"); got != "two\n" {
		t.Fatalf("return to branch = %q", got)
	}
	// A branch name too long to record as a detached HEAD label fails the
	// git command, not the call, so the other effects of the call persist.
	long := strings.Repeat("b", 1100)
	if err := remote.CreateBranch(repo, long, base); err != nil {
		t.Fatal(err)
	}
	script := "echo note > /n; git checkout --detach " + long + " 2>/dev/null; echo status=$?"
	if got := execOK(t, writer, scope, "long", script); got != "status=1\n" {
		t.Fatalf("checkout of an unrecordable label = %q", got)
	}
	if got := execOK(t, reader, scope, "after long", "cat /n && git status | head -n 1"); got != "note\nOn branch main\n" {
		t.Fatalf("after refused checkout = %q", got)
	}
}
