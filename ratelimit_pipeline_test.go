package agentfs_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS"
	"github.com/Suhaibinator/AgentFS/internal/ratelimit"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/shell/gh"
	"github.com/Suhaibinator/AgentFS/vfs"
)

func fakeRegistry() (*ratelimit.Registry, func() []time.Duration) {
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
	return reg, func() []time.Duration { mu.Lock(); defer mu.Unlock(); return append([]time.Duration(nil), slept...) }
}

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// httpBacked reads each file through a rate-limited HTTP client first.
type httpBacked struct {
	scm.Provider
	client *http.Client
}

func (p httpBacked) ReadFile(ctx context.Context, repo, commit, name string) ([]byte, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.test/repos/"+repo+"/contents/"+name, nil)
	resp, err := p.client.Do(req)
	if limit, ok := ratelimit.AsError(err); ok {
		return nil, limit
	}
	if err != nil {
		return nil, err
	}
	resp.Body.Close()
	return p.Provider.ReadFile(ctx, repo, commit, name)
}

// A rate limit inside a pipeline stage is waited out transparently when
// short, and stops the whole script with the *scm.RateLimitError when long,
// rather than ending as a broken pipe or a status the agent sees.
func TestPipelineRateLimits(t *testing.T) {
	for _, retryAfter := range []string{"1", "600"} {
		for _, script := range []string{"cat /repo/README.md | head -1", "cat /repo/README.md | head -1; echo after", "echo x | cat /repo/README.md | head -1 | cat"} {
			t.Run(retryAfter+" "+script, func(t *testing.T) {
				reg, slept := fakeRegistry()
				hits := 0
				client := ratelimit.Wrap(&http.Client{Transport: rtFunc(func(*http.Request) (*http.Response, error) {
					hits++
					if hits == 1 {
						return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {retryAfter}}, Body: io.NopCloser(strings.NewReader(""))}, nil
					}
					return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}"))}, nil
				})}, ratelimit.Options{Policy: ratelimit.GitHub})
				memory := scm.NewMemory()
				pin, err := memory.Seed("o/r", "main", map[string][]byte{"README.md": []byte("line one\nline two\n")})
				if err != nil {
					t.Fatal(err)
				}
				state := vfs.NewState()
				state.Mounts["/repo"] = vfs.Mount{Provider: "p", Repository: "o/r", Commit: pin, Branch: "main"}
				fsys, err := vfs.Open(state, map[string]scm.Provider{"p": httpBacked{Provider: memory, client: client}})
				if err != nil {
					t.Fatal(err)
				}
				var stdout, stderr strings.Builder
				code, err := shell.New().Run(ratelimit.WithRegistry(context.Background(), reg), fsys, script, &stdout, &stderr)
				if retryAfter == "1" {
					if err != nil || code != 0 || !strings.HasPrefix(stdout.String(), "line one\n") || stderr.Len() != 0 || len(slept()) != 1 {
						t.Fatalf("short: code %d err %v stdout %q stderr %q slept %v", code, err, stdout.String(), stderr.String(), slept())
					}
					return
				}
				limit, ok := errors.AsType[*scm.RateLimitError](err)
				if !ok || err != error(limit) || strings.Contains(stdout.String(), "after") {
					t.Fatalf("long: code %d err %v (%T) stdout %q stderr %q", code, err, err, stdout.String(), stderr.String())
				}
			})
		}
	}
}

// The same holds for gh in a pipeline, through the service.
func TestGHPipelineRateLimits(t *testing.T) {
	s := newGHSession(t, gh.Config{})
	reg, slept := fakeRegistry()
	ctx := ratelimit.WithRegistry(context.Background(), reg)
	const command = "gh pr list --state all --json number,title --template '{{range .}}{{tablerow .number .title}}{{end}}' | head -1"
	limited := `{"message":"You have exceeded a secondary rate limit."}`
	s.server.FailNextWithHeader(http.MethodPost, "/graphql", http.StatusTooManyRequests, http.Header{"Retry-After": {"1"}}, limited)
	result, err := s.worker(false).Exec(ctx, s.scope, "short", agentfs.Request{Command: command})
	if err != nil || result.ExitCode != 0 || result.Output != "1  Add Sum\n" || len(slept()) != 1 {
		t.Fatalf("short: %+v %v %v", result, err, slept())
	}
	s.server.FailNextWithHeader(http.MethodPost, "/graphql", http.StatusTooManyRequests, http.Header{"Retry-After": {"600"}}, limited)
	_, err = s.worker(false).Exec(ctx, s.scope, "long", agentfs.Request{Command: command + "; echo after"})
	if _, ok := errors.AsType[*scm.RateLimitError](err); !ok {
		t.Fatalf("long: %v", err)
	}
}
