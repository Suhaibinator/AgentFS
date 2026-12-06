package agentfs_test

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS"
	"github.com/Suhaibinator/AgentFS/internal/ratelimit"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/shell/gh"
)

// TestRateLimitsThroughService runs agent commands against a GitHub that
// rate limits them. A short limit is waited out without the agent seeing
// it; a long one fails the invocation with *scm.RateLimitError for the host,
// which replays the same invocation after the reset.
func TestRateLimitsThroughService(t *testing.T) {
	s := newGHSession(t, gh.Config{})
	var mu sync.Mutex
	now := time.Now()
	var slept []time.Duration
	reg := ratelimit.NewRegistry()
	reg.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	reg.Sleep = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(d)
		slept = append(slept, d)
		return ctx.Err()
	}
	ctx := ratelimit.WithRegistry(context.Background(), reg)
	const command = "gh pr list --state all --json number,title --template '{{range .}}{{tablerow .number .title}}{{end}}'"
	limited := `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`

	// A one-second secondary limit is invisible to the agent.
	s.server.FailNextWithHeader(http.MethodPost, "/graphql", http.StatusTooManyRequests, http.Header{"Retry-After": {"1"}}, limited)
	result, err := s.worker(false).Exec(ctx, s.scope, "short", agentfs.Request{Command: command})
	if err != nil || result.ExitCode != 0 || result.Output != "1  Add Sum\n" {
		t.Fatalf("short limit: %+v, %v", result, err)
	}
	if len(slept) != 1 || slept[0] != time.Second {
		t.Fatalf("slept %v", slept)
	}

	// A ten-minute limit does not fit in the command's 30 seconds. The
	// whole invocation fails for the host, with no receipt and no output.
	s.server.FailNextWithHeader(http.MethodPost, "/graphql", http.StatusTooManyRequests, http.Header{"Retry-After": {"600"}}, limited)
	replay := agentfs.Request{Command: "echo before; " + command + "; echo after"}
	_, err = s.worker(false).Exec(ctx, s.scope, "long", replay)
	limit, ok := errors.AsType[*scm.RateLimitError](err)
	if !ok || !errors.Is(err, scm.ErrRateLimited) || !limit.Secondary || limit.RetryAt.Sub(reg.Now()) != 10*time.Minute {
		t.Fatalf("long limit: %v", err)
	}
	// Further requests fail locally until the limit resets.
	requests := len(s.server.Requests())
	if _, err := s.worker(false).Exec(ctx, s.scope, "long", replay); !errors.Is(err, scm.ErrRateLimited) ||
		len(s.server.Requests()) != requests {
		t.Fatalf("blocked replay reached GitHub: %v", err)
	}
	// After the reset the host replays the same invocation.
	reg.Sleep(context.Background(), 10*time.Minute)
	result, err = s.worker(false).Exec(ctx, s.scope, "long", replay)
	if err != nil || result.ExitCode != 0 || result.Output != "before\n1  Add Sum\nafter\n" {
		t.Fatalf("replay: %+v, %v", result, err)
	}
}
