package agentfs_test

// Retry-safety tests for gh writes: a killer transport stops the worker
// before a request is sent (GitHub never saw it) or after GitHub accepted
// it (the response is lost), and the same invocation key is then retried.

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS"
	"github.com/Suhaibinator/AgentFS/internal/fakegithub"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/github"
	"github.com/Suhaibinator/AgentFS/shell/gh"
)

type killer struct {
	next   http.RoundTripper
	mu     sync.Mutex
	match  func(method, path, body string) bool
	after  bool
	cancel context.CancelFunc
}

func (k *killer) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
		req.Body.Close()
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	k.mu.Lock()
	fire := k.match != nil && k.match(req.Method, req.URL.Path, string(body))
	if fire {
		k.match = nil
	}
	cancel := k.cancel
	k.mu.Unlock()
	if fire && !k.after {
		cancel()
		return nil, context.Canceled
	}
	resp, err := k.next.RoundTrip(req)
	if fire {
		cancel()
		return nil, context.Canceled
	}
	return resp, err
}

// killable rewires the session's GitHub provider through a killer.
func killable(t *testing.T, s *ghSession) *killer {
	k := &killer{next: s.server}
	provider, err := github.New(s.server.APIURL, fakegithub.Token, &http.Client{Transport: k})
	if err != nil {
		t.Fatal(err)
	}
	s.remote.forge = provider
	return k
}

// crash runs command under key and kills the worker when match fires.
func crash(t *testing.T, s *ghSession, k *killer, key, command string, after bool, match func(method, path, body string) bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	k.mu.Lock()
	k.match, k.after, k.cancel = match, after, cancel
	k.mu.Unlock()
	if _, err := s.worker(false).Exec(ctx, s.scope, key, agentfs.Request{Command: command}); err == nil {
		t.Fatalf("%s: expected the worker to die", command)
	}
}

func retry(t *testing.T, s *ghSession, key, command string) agentfs.Result {
	t.Helper()
	return execRequest(t, s.worker(false), s.scope, key, agentfs.Request{Command: command})
}

func isPost(suffix string) func(method, path, body string) bool {
	return func(method, path, _ string) bool { return method == "POST" && strings.HasSuffix(path, suffix) }
}

func mutation(name string) func(method, path, body string) bool {
	return func(_, _, body string) bool { return strings.Contains(body, name) }
}

// A retry adopts an identical comment only when it was created inside the
// retry window. One that an earlier invocation posted before the window
// (more than ClockSkew before this invocation was prepared) is not this
// invocation's, so the retry posts its own.
func TestRetryDoesNotAdoptEarlierInvocationsComment(t *testing.T) {
	s := newGHSession(t, gh.Config{})
	k := killable(t, s)
	s.server.SetNow(time.Now().Add(-30 * time.Second))
	const cmd = "gh pr comment 1 --body Done"
	s.expect(cmd, 0, "~#issuecomment-")
	s.server.SetNow(time.Now())
	crash(t, s, k, "second", cmd, false, isPost("/issues/1/comments"))
	if n := s.server.Count("POST", "/repos/octo/hello/issues/1/comments"); n != 1 {
		t.Fatalf("posts after crash = %d", n)
	}
	r := retry(t, s, "second", cmd)
	if n := len(s.fake.Comments[1]); r.ExitCode != 0 || n != 2 {
		t.Errorf("retry exit=%d output=%q; comments = %d, want 2", r.ExitCode, r.Output, n)
	}
}

func TestRetryDoesNotAdoptEarlierInvocationsIssue(t *testing.T) {
	s := newGHSession(t, gh.Config{})
	k := killable(t, s)
	s.server.SetNow(time.Now().Add(-30 * time.Second))
	const cmd = "gh issue create --title Flaky --body 'TestX is flaky'"
	s.expect(cmd, 0, "~/issues/")
	s.server.SetNow(time.Now())
	crash(t, s, k, "second", cmd, false, isPost("/repos/octo/hello/issues"))
	r := retry(t, s, "second", cmd)
	if n := s.server.Count("POST", "/repos/octo/hello/issues"); r.ExitCode != 0 || n != 2 {
		t.Errorf("retry exit=%d output=%q; issue POSTs = %d, want 2", r.ExitCode, r.Output, n)
	}
}

// Nor does a retry adopt an identical comment made after an earlier attempt
// could have ended.
func TestRetryDoesNotAdoptLaterComment(t *testing.T) {
	s := newGHSession(t, gh.Config{MaxAttemptDuration: time.Minute})
	k := killable(t, s)
	const cmd = "gh pr comment 1 --body Done"
	crash(t, s, k, "late", cmd, false, isPost("/issues/1/comments"))
	s.server.SetNow(time.Now().Add(5 * time.Minute))
	s.expect(cmd, 0, "~#issuecomment-")
	r := retry(t, s, "late", cmd)
	if n := len(s.fake.Comments[1]); r.ExitCode != 0 || n != 2 {
		t.Errorf("retry exit=%d output=%q; comments = %d, want 2", r.ExitCode, r.Output, n)
	}
}

// A comment the earlier attempt posted is adopted, not posted again.
func TestRetryAdoptsOwnComment(t *testing.T) {
	s := newGHSession(t, gh.Config{})
	k := killable(t, s)
	s.server.SetNow(time.Now())
	const cmd = "gh pr comment 1 --body Done"
	crash(t, s, k, "mine", cmd, true, isPost("/issues/1/comments"))
	r := retry(t, s, "mine", cmd)
	if n := len(s.fake.Comments[1]); r.ExitCode != 0 || n != 1 || !strings.Contains(r.Output, "#issuecomment-") {
		t.Errorf("retry exit=%d output=%q; comments = %d, want 1", r.ExitCode, r.Output, n)
	}
}

// pr close --delete-branch: the worker dies after GitHub closed the pull
// request and before the branch was deleted. The retry finishes the job.
func TestRetryCloseDeleteBranch(t *testing.T) {
	s := newGHSession(t, gh.Config{Enable: []string{"pr close", "pr close --delete-branch"}})
	k := killable(t, s)
	s.expect("gh pr checkout 1", 0, "Switched to branch 'fix-sum'\nYour branch is up to date with 'origin/fix-sum'.\n")
	const cmd = "gh pr close 1 --delete-branch -c Superseded; git status | head -1"
	crash(t, s, k, "close", cmd, false, func(method, path, _ string) bool {
		return method == "DELETE" && strings.Contains(path, "/git/refs/")
	})
	if s.fake.Pulls[1].State != "CLOSED" {
		t.Fatalf("state = %s", s.fake.Pulls[1].State)
	}
	r := retry(t, s, "close", cmd)
	want := "✓ Closed pull request octo/hello#1 (Add Sum)\n✓ Deleted branch fix-sum and switched to branch main\nOn branch main\n"
	if _, exists := s.fake.Branches["fix-sum"]; r.ExitCode != 0 || r.Output != want || exists {
		t.Errorf("retry exit=%d output=%q; fix-sum exists=%v", r.ExitCode, r.Output, exists)
	}
	if n := len(s.fake.Comments[1]); n != 1 {
		t.Errorf("closing comments = %d", n)
	}
}

// A pull request someone else closed is still reported as already closed,
// and its branch is left alone.
func TestRetryCloseByAnotherActor(t *testing.T) {
	s := newGHSession(t, gh.Config{Enable: []string{"pr close", "pr close --delete-branch"}})
	k := killable(t, s)
	const cmd = "gh pr close 1 --delete-branch"
	crash(t, s, k, "close", cmd, false, mutation("PullRequestClose"))
	s.server.Lock()
	now := s.server.Tick()
	s.fake.Pulls[1].State, s.fake.Pulls[1].ClosedAt, s.fake.Pulls[1].ClosedBy = "CLOSED", &now, "hubot"
	s.server.Unlock()
	r := retry(t, s, "close", cmd)
	if _, exists := s.fake.Branches["fix-sum"]; r.ExitCode != 0 || !strings.Contains(r.Output, "is already closed") || !exists {
		t.Errorf("retry exit=%d output=%q; fix-sum exists=%v", r.ExitCode, r.Output, exists)
	}
}

// gh pr create && gh pr merge --squash: the worker dies after the merge was
// accepted. GitHub would accept a second pull request for the head, so the
// retry must find the merged one instead of creating another.
func TestRetryCreateThenMerge(t *testing.T) {
	s := newGHSession(t, gh.Config{Enable: []string{"pr merge"}})
	k := killable(t, s)
	s.expect("git checkout docs && printf 'x\\n' >> README.md && git add README.md && git commit -m 'Docs' && git push", 0, "~to docs\n")
	const cmd = "gh pr create --title Docs --body 'Adds docs.' && gh pr merge --squash"
	crash(t, s, k, "ship", cmd, true, mutation("PullRequestMerge"))
	if n := len(s.fake.Pulls); n != 2 {
		t.Fatalf("pulls after first attempt = %d", n)
	}
	r := retry(t, s, "ship", cmd)
	if n := len(s.fake.Pulls); r.ExitCode != 0 || n != 2 || r.Output != "https://github.com/octo/hello/pull/2\n" {
		t.Errorf("retry exit=%d output=%q; pulls = %d", r.ExitCode, r.Output, n)
	}
	if n := s.server.Count("POST", "/graphql"); n == 0 {
		t.Fatal("no GraphQL requests")
	}
}

func TestRetryCreateThenClose(t *testing.T) {
	s := newGHSession(t, gh.Config{Enable: []string{"pr close"}})
	k := killable(t, s)
	s.expect("git checkout docs && printf 'x\\n' >> README.md && git add README.md && git commit -m 'Docs' && git push", 0, "~to docs\n")
	const cmd = "gh pr create --title Docs --body 'Adds docs.' && gh pr close docs"
	crash(t, s, k, "try", cmd, true, mutation("PullRequestClose"))
	r := retry(t, s, "try", cmd)
	want := "https://github.com/octo/hello/pull/2\n✓ Closed pull request octo/hello#2 (Docs)\n"
	if n := len(s.fake.Pulls); r.ExitCode != 0 || n != 2 || r.Output != want {
		t.Errorf("retry exit=%d output=%q; pulls = %d", r.ExitCode, r.Output, n)
	}
}

// gh pr checkout when the mount is already on the pull request's branch
// fast-forwards it to the branch's new tip, as gh's git merge --ff-only
// does, so a later push does not fail with "branch has moved".
func TestPRCheckoutFastForwards(t *testing.T) {
	s := newGHSession(t, gh.Config{})
	s.expect("gh pr checkout 1", 0, "Switched to branch 'fix-sum'\nYour branch is up to date with 'origin/fix-sum'.\n")
	s.expect("gh pr checkout 1", 0, "Already up to date.\n")
	ctx := context.Background()
	tip, _ := s.remote.Resolve(ctx, "octo/hello", "fix-sum")
	next, err := s.remote.Publish(ctx, "octo/hello", "fix-sum", tip, []scm.Change{{Path: "calc/calc.go", Data: []byte(fixedCalc), Mode: 0o644}}, "Reviewer fix")
	if err != nil {
		t.Fatal(err)
	}
	s.expect("echo local > notes.txt && gh pr checkout 1", 1, "~cannot fast-forward: local changes would be overwritten: notes.txt")
	s.expect("rm notes.txt && gh pr checkout 1", 0, "Updating "+tip[:7]+".."+next[:7]+"\nFast-forward\n")
	if got := s.expect("cat calc/calc.go", 0, "~"); got != fixedCalc {
		t.Errorf("calc.go = %q, want the pull request head", got)
	}
	s.expect("printf '// x\\n' >> calc/calc.go && git add calc/calc.go && git commit -m more && git push", 0, "~to fix-sum\n")
}

// Parallel sessions sharing one provider, under -race.
func TestParallelGHSessions(t *testing.T) {
	s := newGHSession(t, gh.Config{})
	var wg sync.WaitGroup
	cmds := []string{
		"gh pr view 1 --json title,comments,reviews,statusCheckRollup --jq .title",
		"gh pr comment 1 --body hi",
		"gh issue create --title t --body b",
		"gh run view 77 --log-failed",
		"gh pr checks 1; gh pr status",
		"gh api repos/octo/hello/pulls/1 --jq .number",
		"gh pr list --search 'is:open' --json number",
		"gh auth status",
	}
	for i := range 16 {
		wg.Go(func() {
			w := s.worker(false)
			scope := s.scope
			scope.SessionID = uint64(100 + i)
			for j, c := range cmds {
				if _, err := w.Exec(context.Background(), scope, "k"+string(rune('a'+j)), agentfs.Request{Command: c}); err != nil {
					t.Errorf("%s: %v", c, err)
				}
			}
		})
	}
	wg.Wait()
}

// issue create retry pages through every issue the account opened in the
// window, however many other sessions sharing the account opened.
func TestRetryIssueCreateBusyAccount(t *testing.T) {
	s := newGHSession(t, gh.Config{})
	k := killable(t, s)
	s.server.SetNow(time.Now())
	const cmd = "gh issue create --title Flaky --body 'TestX is flaky'"
	crash(t, s, k, "busy", cmd, true, isPost("/repos/octo/hello/issues"))
	s.server.Lock()
	for range 250 {
		s.server.AddIssue(s.fake, "other", "other")
	}
	s.server.Unlock()
	r := retry(t, s, "busy", cmd)
	n := 0
	for _, is := range s.fake.Issues {
		if is.Title == "Flaky" {
			n++
		}
	}
	if r.ExitCode != 0 || n != 1 || r.Output != "https://github.com/octo/hello/issues/2\n" {
		t.Errorf("retry exit=%d output=%q; Flaky issues = %d", r.ExitCode, r.Output, n)
	}
}

func TestRetryMergeDeleteBranch(t *testing.T) {
	s := newGHSession(t, gh.Config{Enable: []string{"pr merge", "pr merge --delete-branch"}})
	k := killable(t, s)
	s.expect("gh pr checkout 1", 0, "~")
	const cmd = "gh pr merge --squash --delete-branch && git status | head -1"
	crash(t, s, k, "m", cmd, true, mutation("PullRequestMerge"))
	r := retry(t, s, "m", cmd)
	if _, exists := s.fake.Branches["fix-sum"]; r.ExitCode != 0 || exists || !strings.HasSuffix(r.Output, "On branch main\n") {
		t.Errorf("retry exit=%d output=%q; branch exists=%v", r.ExitCode, r.Output, exists)
	}
}

// Error responses are reported briefly and with a failing status.
func TestGHErrorShapes(t *testing.T) {
	s := newGHSession(t, gh.Config{})
	for _, step := range []struct {
		method, path string
		status       int
		body         string
		command      string
		want         string
	}{
		{"POST", "/repos/octo/hello/issues/1/comments", 502, "<html>" + strings.Repeat("x", 200000) + "</html>", "gh pr comment 1 --body hi",
			"HTTP 502 (https://api.github.com/repos/octo/hello/issues/1/comments)\n"},
		{"POST", "/graphql", 500, `{"message":"boom"}`, "gh pr view 1", "HTTP 500: boom (https://api.github.com/graphql)\n"},
		{"POST", "/graphql", 200, `{"data":null,"errors":[{"message":"Something went wrong","type":"INTERNAL"}]}`, "gh pr checks 1", "GraphQL: Something went wrong\n"},
		{"POST", "/graphql", 200, `not json`, "gh pr list", "could not decode SCM API response\n"},
		{"GET", "/repos/octo/hello/actions/runs/77", 403, `{"message":"API rate limit \u001b[2J exceeded."}`, "gh run view 77",
			"failed to get run: HTTP 403: API rate limit ^[[2J exceeded. (https://api.github.com/repos/octo/hello/actions/runs/77)\n"},
	} {
		s.server.FailNext(step.method, step.path, step.status, step.body)
		s.expect(step.command, 1, step.want)
	}
}
