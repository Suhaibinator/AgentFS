package github_test

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/internal/fakegithub"
	"github.com/Suhaibinator/AgentFS/internal/ratelimit"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/github"
)

// limitedContext gives a test its own limiter state with a clock that
// records sleeps instead of making them, and the shell's 30-second budget.
func limitedContext(t *testing.T) (context.Context, func() []time.Duration) {
	t.Helper()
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
	ctx, cancel := context.WithTimeout(ratelimit.WithRegistry(context.Background(), reg), 30*time.Second)
	t.Cleanup(cancel)
	return ctx, func() []time.Duration { mu.Lock(); defer mu.Unlock(); return append([]time.Duration(nil), slept...) }
}

func requestsTo(server *fakegithub.Server, path string) int {
	n := 0
	for _, req := range server.Requests() {
		if req.Path == path {
			n++
		}
	}
	return n
}

func TestPrimaryRateLimitReachesTheCallerTyped(t *testing.T) {
	server, provider := fakeForge(t)
	ctx, slept := limitedContext(t)
	reset := time.Now().Add(time.Hour)
	server.FailNextWithHeader(http.MethodGet, "/user", http.StatusForbidden, http.Header{
		"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Resource": {"core"}, "X-Ratelimit-Reset": {strconv.FormatInt(reset.Unix(), 10)},
	}, `{"message":"API rate limit exceeded for user ID 1.","documentation_url":"https://docs.github.com/rest/overview/rate-limits-for-the-rest-api"}`)
	_, err := provider.Viewer(ctx)
	limit, ok := errors.AsType[*scm.RateLimitError](err)
	if !ok || !errors.Is(err, scm.ErrRateLimited) || limit.Resource != "core" || errors.Is(err, fs.ErrPermission) {
		t.Fatalf("Viewer error = %v", err)
	}
	if !strings.Contains(err.Error(), "GitHub API rate limit (core) reached; resets at ") {
		t.Fatalf("message %q", err.Error())
	}
	if _, err := provider.Viewer(ctx); !errors.Is(err, scm.ErrRateLimited) || requestsTo(server, "/user") != 1 || len(slept()) != 0 {
		t.Fatalf("second Viewer: %v after %d requests, slept %v", err, requestsTo(server, "/user"), slept())
	}
}

func TestSecondaryRateLimitIsWaitedOut(t *testing.T) {
	server, provider := fakeForge(t)
	server.AddRepo("octo", "hello")
	ctx, slept := limitedContext(t)
	server.FailNextWithHeader(http.MethodGet, "/user", http.StatusForbidden, http.Header{"Retry-After": {"1"}},
		`{"message":"You have exceeded a secondary rate limit and have been temporarily blocked from content creation."}`)
	viewer, err := provider.Viewer(ctx)
	if err != nil || viewer.Login == "" || requestsTo(server, "/user") != 2 {
		t.Fatalf("Viewer = %+v, %v", viewer, err)
	}
	if got := slept(); len(got) != 1 || got[0] != time.Second {
		t.Fatalf("slept %v", got)
	}
}

func TestPermissionForbiddenIsNotARateLimit(t *testing.T) {
	server, provider := fakeForge(t)
	ctx, slept := limitedContext(t)
	server.FailNextWithHeader(http.MethodGet, "/user", http.StatusForbidden, http.Header{"X-Ratelimit-Remaining": {"4999"}},
		`{"message":"Resource not accessible by personal access token"}`)
	_, err := provider.Viewer(ctx)
	if errors.Is(err, scm.ErrRateLimited) || !strings.Contains(err.Error(), "Resource not accessible") ||
		requestsTo(server, "/user") != 1 || len(slept()) != 0 {
		t.Fatalf("Viewer error = %v", err)
	}
}

func TestGraphQLRateLimitedIsWaitedOut(t *testing.T) {
	ctx, slept := limitedContext(t)
	reset := time.Now().Add(2 * time.Second)
	var bodies []string
	provider, err := github.New("https://api.github.test", "token", &http.Client{Transport: roundTripper(func(req *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(req.Body)
		bodies = append(bodies, string(body))
		header := http.Header{"Content-Type": {"application/json"}}
		reply := `{"data":{"viewer":{"login":"octocat"}}}`
		if len(bodies) == 1 {
			header.Set("X-Ratelimit-Remaining", "0")
			header.Set("X-Ratelimit-Resource", "graphql")
			header.Set("X-Ratelimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			reply = `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for user ID 1."}]}`
		}
		return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(strings.NewReader(reply))}, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	if err := github.GraphQLForTest(provider, ctx); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 2 || bodies[0] != bodies[1] || len(slept()) != 1 {
		t.Fatalf("bodies %q, slept %v", bodies, slept())
	}
}

// A rate-limited log download asks the API for a new signed URL after the
// wait, because the old one may have expired.
func TestLogDownloadRequestsAFreshRedirect(t *testing.T) {
	server, provider := fakeForge(t)
	seedRuns(server)
	ctx, slept := limitedContext(t)
	logs := server.LogClient()
	var downloads []string
	blocked := false
	if err := provider.WithActionsLogs(github.LogConfig{
		RedirectOrigins: []string{"https://" + fakegithub.LogHost},
		DownloadClient: &http.Client{Transport: roundTripper(func(req *http.Request) (*http.Response, error) {
			downloads = append(downloads, req.URL.String())
			if blocked {
				return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": {"600"}}, Body: http.NoBody}, nil
			}
			if len(downloads) == 1 {
				return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": {"1"}},
					Body: http.NoBody, Request: req}, nil
			}
			return logs.Transport.RoundTrip(req)
		})},
	}); err != nil {
		t.Fatal(err)
	}
	log, _, err := provider.JobLog(ctx, "octo/hello", 1, 1<<20)
	if err != nil || string(log) != "boom\n" {
		t.Fatalf("JobLog = %q, %v", log, err)
	}
	if n := requestsTo(server, "/repos/octo/hello/actions/jobs/1/logs"); n != 2 || len(downloads) != 2 {
		t.Fatalf("%d redirects, downloads %v", n, downloads)
	}
	if got := slept(); len(got) != 1 || got[0] != time.Second {
		t.Fatalf("slept %v", got)
	}

	// A wait longer than the deadline fails at once, without a third
	// redirect.
	blocked = true
	ctx, _ = limitedContext(t)
	if _, _, err := provider.JobLog(ctx, "octo/hello", 1, 1<<20); !errors.Is(err, scm.ErrRateLimited) {
		t.Fatalf("JobLog = %v", err)
	}
	if n := requestsTo(server, "/repos/octo/hello/actions/jobs/1/logs"); n != 3 {
		t.Fatalf("%d redirects", n)
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
