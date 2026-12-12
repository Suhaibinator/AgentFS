package ratelimit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
)

// fakeClock records sleeps instead of making them.
type fakeClock struct {
	mu    sync.Mutex
	now   time.Time
	slept []time.Duration
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.slept = append(c.slept, d)
	c.mu.Unlock()
	return ctx.Err()
}

func (c *fakeClock) Slept() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.slept...)
}

func testRegistry() (*Registry, *fakeClock) {
	clock := &fakeClock{now: time.Now().Truncate(time.Second)}
	reg := NewRegistry()
	reg.Now, reg.Sleep = clock.Now, clock.Sleep
	reg.Jitter = func(d time.Duration) time.Duration { return d }
	return reg, clock
}

// script is an upstream that answers each request with the next response.
type script struct {
	mu        sync.Mutex
	responses []func(*http.Request) *http.Response
	requests  []*http.Request
	bodies    []string
}

func (s *script) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
		req.Body.Close()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, req)
	s.bodies = append(s.bodies, string(body))
	if len(s.responses) == 0 {
		return response(http.StatusOK, nil, `{}`), nil
	}
	next := s.responses[0]
	s.responses = s.responses[1:]
	if next == nil {
		return nil, errors.New("connection reset")
	}
	return next(req), nil
}

func (s *script) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

func reply(status int, header http.Header, body string) func(*http.Request) *http.Response {
	return func(*http.Request) *http.Response { return response(status, header, body) }
}

func response(status int, header http.Header, body string) *http.Response {
	if header == nil {
		header = http.Header{}
	}
	if header.Get("Content-Type") == "" && strings.HasPrefix(body, "{") {
		header.Set("Content-Type", "application/json")
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body))}
}

func headers(pairs ...string) http.Header {
	h := http.Header{}
	for i := 0; i+1 < len(pairs); i += 2 {
		h.Set(pairs[i], pairs[i+1])
	}
	return h
}

func client(upstream http.RoundTripper, options Options) *http.Client {
	return Wrap(&http.Client{Transport: upstream}, options)
}

// do sends a request and returns the status or the error.
func do(t *testing.T, ctx context.Context, c *http.Client, method, url, token string, body []byte) (int, error) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode, nil
}

// deadline returns a context with the shell's default 30-second budget.
func deadline(t *testing.T, reg *Registry) context.Context {
	ctx, cancel := context.WithTimeout(WithRegistry(context.Background(), reg), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func rateLimitError(t *testing.T, err error) *scm.RateLimitError {
	t.Helper()
	if !errors.Is(err, scm.ErrRateLimited) {
		t.Fatalf("error = %v, want a rate limit", err)
	}
	limit, ok := AsError(err)
	if !ok {
		t.Fatalf("error = %v has no *scm.RateLimitError", err)
	}
	return limit
}

const api = "https://api.github.test/repos/o/r/commits"

func TestGitHubPrimaryLimitFailsFastAndBlocksTheKey(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			reg, clock := testRegistry()
			reset := clock.Now().Add(40 * time.Minute)
			upstream := &script{responses: []func(*http.Request) *http.Response{
				reply(status, headers("X-Ratelimit-Remaining", "0", "X-Ratelimit-Limit", "5000",
					"X-Ratelimit-Reset", strconv.FormatInt(reset.Unix(), 10), "X-Ratelimit-Resource", "core"),
					`{"message":"API rate limit exceeded for user ID 1."}`),
			}}
			c := client(upstream, Options{Policy: GitHub})
			ctx := deadline(t, reg)
			_, err := do(t, ctx, c, http.MethodGet, api, "a", nil)
			limit := rateLimitError(t, err)
			if limit.Provider != "GitHub" || limit.Resource != "core" || limit.Secondary || limit.Status != status ||
				!limit.RetryAt.Equal(reset.Add(time.Second)) {
				t.Fatalf("limit = %+v", limit)
			}
			want := "GitHub API rate limit (core) reached; resets at " + reset.Add(time.Second).UTC().Format("15:04:05") + " UTC"
			if limit.Error() != want {
				t.Fatalf("message = %q, want %q", limit.Error(), want)
			}
			// The key stays blocked: the next request fails without
			// reaching GitHub.
			if _, err := do(t, ctx, c, http.MethodGet, api, "a", nil); !errors.Is(err, scm.ErrRateLimited) || upstream.count() != 1 {
				t.Fatalf("second request: %v after %d upstream requests", err, upstream.count())
			}
			// Another credential and another resource are not blocked.
			if _, err := do(t, ctx, c, http.MethodGet, api, "b", nil); err != nil {
				t.Fatal(err)
			}
			if _, err := do(t, ctx, c, http.MethodGet, "https://api.github.test/search/issues", "a", nil); err != nil {
				t.Fatal(err)
			}
			if len(clock.Slept()) != 0 {
				t.Fatalf("slept %v", clock.Slept())
			}
		})
	}
}

func TestGitHubPrimaryLimitWaitsWhenTheResetIsNear(t *testing.T) {
	reg, clock := testRegistry()
	reset := clock.Now().Add(3 * time.Second)
	upstream := &script{responses: []func(*http.Request) *http.Response{
		reply(http.StatusTooManyRequests, headers("X-Ratelimit-Remaining", "0", "X-Ratelimit-Reset", strconv.FormatInt(reset.Unix(), 10)), `{}`),
	}}
	status, err := do(t, deadline(t, reg), client(upstream, Options{Policy: GitHub}), http.MethodGet, api, "a", nil)
	if err != nil || status != http.StatusOK || upstream.count() != 2 {
		t.Fatalf("status %d, err %v, %d requests", status, err, upstream.count())
	}
	if slept := clock.Slept(); len(slept) != 1 || slept[0] != 4*time.Second {
		t.Fatalf("slept %v, want the reset plus one second", slept)
	}
}

func TestGitHubSecondaryLimits(t *testing.T) {
	secondary := `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again.","documentation_url":"https://docs.github.com/rest/overview/rate-limits-for-the-rest-api#about-secondary-rate-limits"}`
	t.Run("retry-after", func(t *testing.T) {
		reg, clock := testRegistry()
		upstream := &script{responses: []func(*http.Request) *http.Response{
			reply(http.StatusForbidden, headers("Retry-After", "2", "X-Ratelimit-Remaining", "4000"), secondary),
		}}
		status, err := do(t, deadline(t, reg), client(upstream, Options{Policy: GitHub}), http.MethodGet, api, "a", nil)
		if err != nil || status != http.StatusOK || upstream.count() != 2 {
			t.Fatalf("status %d, err %v, %d requests", status, err, upstream.count())
		}
		if slept := clock.Slept(); len(slept) != 1 || slept[0] != 2*time.Second {
			t.Fatalf("slept %v", slept)
		}
	})
	t.Run("message only", func(t *testing.T) {
		reg, clock := testRegistry()
		upstream := &script{responses: []func(*http.Request) *http.Response{
			reply(http.StatusForbidden, headers("X-Ratelimit-Remaining", "4000"), secondary),
		}}
		c := client(upstream, Options{Policy: GitHub})
		ctx := deadline(t, reg)
		_, err := do(t, ctx, c, http.MethodGet, api, "a", nil)
		limit := rateLimitError(t, err)
		// At least a minute, which does not fit in 30 seconds.
		if !limit.Secondary || !limit.RetryAt.Equal(clock.Now().Add(time.Minute)) || len(clock.Slept()) != 0 {
			t.Fatalf("limit %+v, slept %v", limit, clock.Slept())
		}
		// A secondary limit applies to every resource of the credential.
		if _, err := do(t, ctx, c, http.MethodGet, "https://api.github.test/graphql", "a", nil); !errors.Is(err, scm.ErrRateLimited) || upstream.count() != 1 {
			t.Fatalf("graphql after a secondary limit: %v, %d requests", err, upstream.count())
		}
	})
	t.Run("message only without a deadline doubles from a minute", func(t *testing.T) {
		reg, clock := testRegistry()
		reg.MaxWait = 5 * time.Minute
		upstream := &script{responses: []func(*http.Request) *http.Response{
			reply(http.StatusTooManyRequests, nil, `{"message":"slow down"}`),
			reply(http.StatusTooManyRequests, nil, `{"message":"slow down"}`),
		}}
		ctx := WithRegistry(context.Background(), reg)
		status, err := do(t, ctx, client(upstream, Options{Policy: GitHub}), http.MethodGet, api, "a", nil)
		if err != nil || status != http.StatusOK {
			t.Fatal(status, err)
		}
		if slept := clock.Slept(); len(slept) != 2 || slept[0] != time.Minute || slept[1] != 2*time.Minute {
			t.Fatalf("slept %v", slept)
		}
	})
}

func TestGitHubPermissionErrorIsNotRetried(t *testing.T) {
	reg, clock := testRegistry()
	upstream := &script{responses: []func(*http.Request) *http.Response{
		reply(http.StatusForbidden, headers("X-Ratelimit-Remaining", "4999"), `{"message":"Resource not accessible by integration"}`),
	}}
	c := client(upstream, Options{Policy: GitHub})
	ctx := deadline(t, reg)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, api, nil)
	resp, err := c.Do(req)
	if err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatal(resp, err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "Resource not accessible") || upstream.count() != 1 || len(clock.Slept()) != 0 {
		t.Fatalf("body %q, %d requests, slept %v", body, upstream.count(), clock.Slept())
	}
	if status, err := do(t, ctx, c, http.MethodGet, api, "", nil); err != nil || status != http.StatusOK {
		t.Fatalf("the key was blocked: %d %v", status, err)
	}
}

func TestGitHubGraphQLRateLimited(t *testing.T) {
	reg, clock := testRegistry()
	reset := clock.Now().Add(2 * time.Second)
	limited := `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for user ID 1."}]}`
	upstream := &script{responses: []func(*http.Request) *http.Response{
		reply(http.StatusOK, headers("X-Ratelimit-Remaining", "0", "X-Ratelimit-Resource", "graphql",
			"X-Ratelimit-Reset", strconv.FormatInt(reset.Unix(), 10)), limited),
		reply(http.StatusOK, nil, `{"data":{"viewer":{"login":"octocat"}}}`),
	}}
	c := client(upstream, Options{Policy: GitHub})
	req, _ := http.NewRequestWithContext(deadline(t, reg), http.MethodPost, "https://api.github.test/graphql",
		strings.NewReader(`{"query":"query { viewer { login } }"}`))
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != `{"data":{"viewer":{"login":"octocat"}}}` || upstream.count() != 2 {
		t.Fatalf("body %q after %d requests", body, upstream.count())
	}
	if upstream.bodies[1] != upstream.bodies[0] {
		t.Fatalf("retried body %q, want %q", upstream.bodies[1], upstream.bodies[0])
	}
	if slept := clock.Slept(); len(slept) != 1 || slept[0] != 3*time.Second {
		t.Fatalf("slept %v", slept)
	}

	// A response that only mentions RATE_LIMITED in its data is not limited.
	upstream = &script{responses: []func(*http.Request) *http.Response{
		reply(http.StatusOK, nil, `{"data":{"title":"RATE_LIMITED"}}`),
	}}
	if status, err := do(t, deadline(t, reg), client(upstream, Options{Policy: GitHub}), http.MethodPost, "https://api.github.test/graphql", "", []byte(`{}`)); err != nil || status != 200 || upstream.count() != 1 {
		t.Fatal(status, err, upstream.count())
	}
}

func TestGitHubWritesAreSerializedAndPaced(t *testing.T) {
	reg, clock := testRegistry()
	upstream := &script{}
	c := client(upstream, Options{Policy: GitHub})
	ctx := deadline(t, reg)
	for range 2 {
		if _, err := do(t, ctx, c, http.MethodPost, "https://api.github.test/repos/o/r/issues", "a", []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
	}
	if slept := clock.Slept(); len(slept) != 1 || slept[0] != time.Second {
		t.Fatalf("slept %v, want one second between writes", slept)
	}
	// Reads and GraphQL queries are not paced; mutations are.
	for _, query := range []string{`query { viewer { login } }`, `# comment\nquery Q { a }`} {
		payload := fmt.Appendf(nil, `{"query":%q}`, query)
		if _, err := do(t, ctx, c, http.MethodPost, "https://api.github.test/graphql", "a", payload); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := do(t, ctx, c, http.MethodGet, api, "a", nil); err != nil {
		t.Fatal(err)
	}
	if len(clock.Slept()) != 1 {
		t.Fatalf("reads were paced: %v", clock.Slept())
	}
	if _, err := do(t, ctx, c, http.MethodPost, "https://api.github.test/graphql", "a", []byte(`{"query":"mutation { addComment }"}`)); err != nil {
		t.Fatal(err)
	}
	if slept := clock.Slept(); len(slept) != 2 || slept[1] != time.Second {
		t.Fatalf("mutation was not paced: %v", slept)
	}
}

func TestWritesRetryOnlyOnARateLimit(t *testing.T) {
	reg, clock := testRegistry()
	upstream := &script{responses: []func(*http.Request) *http.Response{
		reply(http.StatusTooManyRequests, headers("Retry-After", "1"), "Too Many Requests"),
	}}
	c := client(upstream, Options{Policy: GitLab})
	ctx := deadline(t, reg)
	status, err := do(t, ctx, c, http.MethodPost, "https://gitlab.test/api/v4/projects/1/issues", "a", []byte(`{"title":"x"}`))
	if err != nil || status != http.StatusOK || upstream.count() != 2 || upstream.bodies[1] != `{"title":"x"}` {
		t.Fatalf("429: status %d, err %v, %d requests, bodies %q", status, err, upstream.count(), upstream.bodies)
	}
	if slept := clock.Slept(); len(slept) != 1 || slept[0] != time.Second {
		t.Fatalf("slept %v", slept)
	}

	for _, failure := range []func(*http.Request) *http.Response{
		reply(http.StatusBadGateway, nil, "bad gateway"),
		reply(http.StatusServiceUnavailable, nil, "<html>down</html>"),
		nil, // connection reset
	} {
		upstream = &script{responses: []func(*http.Request) *http.Response{failure}}
		_, err := do(t, ctx, client(upstream, Options{Policy: Generic}), http.MethodPost, "https://gitea.test/repo.git/git-receive-pack", "", []byte("pack"))
		if errors.Is(err, scm.ErrRateLimited) || upstream.count() != 1 {
			t.Fatalf("write was retried or reported as a rate limit: %v, %d requests", err, upstream.count())
		}
	}

	// GETs retry 502, 503 and 504 briefly.
	upstream = &script{responses: []func(*http.Request) *http.Response{
		reply(http.StatusBadGateway, nil, ""), reply(http.StatusGatewayTimeout, nil, ""),
	}}
	if status, err := do(t, ctx, client(upstream, Options{Policy: GitHub}), http.MethodGet, api, "a", nil); err != nil || status != 200 || upstream.count() != 3 {
		t.Fatalf("GET after 502 and 504: %d %v %d", status, err, upstream.count())
	}
	upstream = &script{responses: []func(*http.Request) *http.Response{
		reply(http.StatusBadGateway, nil, ""), reply(http.StatusBadGateway, nil, ""), reply(http.StatusBadGateway, nil, ""),
	}}
	if status, err := do(t, ctx, client(upstream, Options{Policy: GitHub}), http.MethodGet, api, "a", nil); err != nil || status != 502 || upstream.count() != 3 {
		t.Fatalf("GET retries are bounded: %d %v %d", status, err, upstream.count())
	}
}

func TestUnrewindableBodyIsNotResent(t *testing.T) {
	reg, _ := testRegistry()
	upstream := &script{responses: []func(*http.Request) *http.Response{
		reply(http.StatusTooManyRequests, headers("Retry-After", "1"), ""),
	}}
	req, _ := http.NewRequestWithContext(deadline(t, reg), http.MethodPost, "https://gitlab.test/api/v4/x", io.MultiReader(strings.NewReader("body")))
	_, err := client(upstream, Options{Policy: GitLab}).Do(req)
	rateLimitError(t, err)
	if upstream.count() != 1 {
		t.Fatalf("%d requests", upstream.count())
	}
}

func TestGitLabSignals(t *testing.T) {
	reset := func(clock *fakeClock, d time.Duration) string {
		return strconv.FormatInt(clock.Now().Add(d).Unix(), 10)
	}
	for _, test := range []struct {
		name   string
		header func(*fakeClock) http.Header
		want   time.Duration
	}{
		{"full headers", func(c *fakeClock) http.Header {
			return headers("Retry-After", "3", "RateLimit-Name", "throttle_authenticated_api", "RateLimit-Limit", "60",
				"RateLimit-Observed", "61", "RateLimit-Remaining", "0", "RateLimit-Reset", reset(c, 9*time.Second),
				"RateLimit-ResetTime", c.Now().Add(9*time.Second).UTC().Format(http.TimeFormat))
		}, 3 * time.Second},
		{"retry-after only", func(*fakeClock) http.Header { return headers("Retry-After", "5") }, 5 * time.Second},
		{"reset only", func(c *fakeClock) http.Header { return headers("RateLimit-Reset", reset(c, 4*time.Second)) }, 4 * time.Second},
		{"no headers", func(*fakeClock) http.Header { return nil }, time.Second},
	} {
		t.Run(test.name, func(t *testing.T) {
			reg, clock := testRegistry()
			upstream := &script{responses: []func(*http.Request) *http.Response{
				reply(http.StatusTooManyRequests, test.header(clock), "Retry later\n"),
			}}
			status, err := do(t, deadline(t, reg), client(upstream, Options{Policy: GitLab}), http.MethodGet, "https://gitlab.test/api/v4/projects/1", "a", nil)
			if err != nil || status != 200 || upstream.count() != 2 {
				t.Fatalf("status %d, err %v, %d requests", status, err, upstream.count())
			}
			if slept := clock.Slept(); len(slept) != 1 || slept[0] != test.want {
				t.Fatalf("slept %v, want %v", slept, test.want)
			}
		})
	}

	t.Run("header-less backoff doubles with jitter", func(t *testing.T) {
		reg, clock := testRegistry()
		reg.Jitter = func(d time.Duration) time.Duration { return d / 2 }
		upstream := &script{responses: []func(*http.Request) *http.Response{
			reply(http.StatusTooManyRequests, nil, ""), reply(http.StatusTooManyRequests, nil, ""), reply(http.StatusTooManyRequests, nil, ""),
		}}
		if _, err := do(t, deadline(t, reg), client(upstream, Options{Policy: GitLab}), http.MethodGet, "https://gitlab.test/api/v4/x", "a", nil); err != nil {
			t.Fatal(err)
		}
		if slept := clock.Slept(); fmt.Sprint(slept) != "[500ms 1s 2s]" {
			t.Fatalf("slept %v", slept)
		}
	})

	t.Run("403 is not a rate limit", func(t *testing.T) {
		reg, _ := testRegistry()
		upstream := &script{responses: []func(*http.Request) *http.Response{reply(http.StatusForbidden, nil, "")}}
		if status, err := do(t, deadline(t, reg), client(upstream, Options{Policy: GitLab}), http.MethodGet, "https://gitlab.test/api/v4/x", "a", nil); err != nil || status != 403 || upstream.count() != 1 {
			t.Fatal(status, err, upstream.count())
		}
	})
}

func TestCodebergSignals(t *testing.T) {
	const url = "https://codeberg.test/api/v1/repos/o/r/commits"
	t.Run("RateLimit r=0 with Retry-After 600 fails at once", func(t *testing.T) {
		reg, clock := testRegistry()
		upstream := &script{responses: []func(*http.Request) *http.Response{
			reply(http.StatusTooManyRequests, headers("Retry-After", "600", "RateLimit-Policy", `"baseline";q=2000;w=600`,
				"RateLimit", `"baseline";r=0;t=600`, "Content-Type", "text/html"), "<html><body>Too many requests</body></html>"),
		}}
		c := client(upstream, Options{Policy: Generic})
		ctx := deadline(t, reg)
		_, err := do(t, ctx, c, http.MethodGet, url, "a", nil)
		limit := rateLimitError(t, err)
		if limit.Provider != "codeberg.test" || limit.Status != 429 || !limit.RetryAt.Equal(clock.Now().Add(600*time.Second)) || len(clock.Slept()) != 0 {
			t.Fatalf("limit %+v, slept %v", limit, clock.Slept())
		}
		// Every credential shares the host's limit.
		if _, err := do(t, ctx, c, http.MethodGet, url, "b", nil); !errors.Is(err, scm.ErrRateLimited) || upstream.count() != 1 {
			t.Fatalf("second request %v, %d requests", err, upstream.count())
		}
	})
	t.Run("HTML proxy 429 and HTTP-date Retry-After", func(t *testing.T) {
		reg, clock := testRegistry()
		at := clock.Now().Add(2 * time.Second).UTC().Format(http.TimeFormat)
		upstream := &script{responses: []func(*http.Request) *http.Response{
			reply(http.StatusTooManyRequests, headers("Retry-After", at, "Content-Type", "text/html"), "<html>429</html>"),
		}}
		if status, err := do(t, deadline(t, reg), client(upstream, Options{Policy: Generic}), http.MethodGet, url, "", nil); err != nil || status != 200 {
			t.Fatal(status, err)
		}
		if slept := clock.Slept(); len(slept) != 1 || slept[0] != 2*time.Second {
			t.Fatalf("slept %v", slept)
		}
	})
	t.Run("QoS 503", func(t *testing.T) {
		reg, clock := testRegistry()
		upstream := &script{responses: []func(*http.Request) *http.Response{
			reply(http.StatusServiceUnavailable, headers("Content-Type", "text/plain"), "Service Unavailable\n"),
		}}
		// Gitea's QoS sheds load before handling the request, so even a
		// push is sent again.
		if status, err := do(t, deadline(t, reg), client(upstream, Options{Policy: Generic}), http.MethodPost, "https://codeberg.test/o/r.git/git-receive-pack", "", []byte("pack")); err != nil || status != 200 || upstream.count() != 2 {
			t.Fatal(status, err, upstream.count())
		}
		if slept := clock.Slept(); len(slept) != 1 || slept[0] != time.Second {
			t.Fatalf("slept %v", slept)
		}
	})
	t.Run("blocked is not retried", func(t *testing.T) {
		for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests} {
			reg, clock := testRegistry()
			upstream := &script{responses: []func(*http.Request) *http.Response{
				reply(status, headers("Content-Type", "text/plain"), "Your IP address has been blocked due to excessive requests.\n"),
			}}
			got, err := do(t, deadline(t, reg), client(upstream, Options{Policy: Generic}), http.MethodGet, url, "", nil)
			if err != nil || got != status || upstream.count() != 1 || len(clock.Slept()) != 0 {
				t.Fatalf("%d: got %d %v after %d requests", status, got, err, upstream.count())
			}
		}
	})
	t.Run("pacing spreads the last requests of a window", func(t *testing.T) {
		reg, clock := testRegistry()
		low := headers("RateLimit-Policy", `"baseline";q=2000;w=600`, "RateLimit", `"baseline";r=99;t=600`)
		upstream := &script{responses: []func(*http.Request) *http.Response{reply(200, low, "{}"), reply(200, low, "{}")}}
		c := client(upstream, Options{Policy: Generic})
		ctx := deadline(t, reg)
		for range 2 {
			if _, err := do(t, ctx, c, http.MethodGet, url, "", nil); err != nil {
				t.Fatal(err)
			}
		}
		// 99 left of 2000 is under 10%: the second request waits, capped
		// at MaxPace (six seconds would be its share).
		if slept := clock.Slept(); len(slept) != 1 || slept[0] != time.Second {
			t.Fatalf("slept %v", slept)
		}
	})
	t.Run("the last request of a window blocks the host until the reset", func(t *testing.T) {
		reg, _ := testRegistry()
		upstream := &script{responses: []func(*http.Request) *http.Response{
			reply(200, headers("RateLimit", `"baseline";r=0;t=600`), "{}"),
		}}
		c := client(upstream, Options{Policy: Generic})
		ctx := deadline(t, reg)
		if _, err := do(t, ctx, c, http.MethodGet, url, "", nil); err != nil {
			t.Fatal(err)
		}
		if _, err := do(t, ctx, c, http.MethodGet, url, "", nil); !errors.Is(err, scm.ErrRateLimited) || upstream.count() != 1 {
			t.Fatalf("%v after %d requests", err, upstream.count())
		}
	})
}

func TestDeadlineDecidesBetweenWaitingAndFailing(t *testing.T) {
	for _, test := range []struct {
		budget, retryAfter time.Duration
		wait               bool
	}{
		{30 * time.Second, 20 * time.Second, true},
		{30 * time.Second, 29 * time.Second, false}, // within the margin
		{5 * time.Second, 10 * time.Second, false},
		{0, 50 * time.Second, true}, // no deadline: MaxWait applies
		{0, 2 * time.Minute, false}, // beyond MaxWait
		{10 * time.Minute, 2 * time.Minute, false},
	} {
		reg, clock := testRegistry()
		ctx := WithRegistry(context.Background(), reg)
		if test.budget > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, test.budget)
			defer cancel()
		}
		upstream := &script{responses: []func(*http.Request) *http.Response{
			reply(http.StatusTooManyRequests, headers("Retry-After", strconv.Itoa(int(test.retryAfter.Seconds()))), ""),
		}}
		_, err := do(t, ctx, client(upstream, Options{Policy: GitLab}), http.MethodGet, "https://gitlab.test/api/v4/x", "", nil)
		if waited := len(clock.Slept()) == 1; waited != test.wait || (err == nil) != test.wait {
			t.Errorf("budget %v, Retry-After %v: slept %v, err %v", test.budget, test.retryAfter, clock.Slept(), err)
		}
	}
}

// The shell measures waits against the script's deadline, so a command
// with a shorter deadline of its own waits instead of failing.
func TestWaitDeadlineDecidesWhetherAWaitFits(t *testing.T) {
	for _, test := range []struct {
		script, retryAfter time.Duration
		wait               bool
	}{
		{30 * time.Second, 3 * time.Second, true},
		{30 * time.Second, 29 * time.Second, false}, // within the margin
		{4 * time.Second, 3 * time.Second, false},
	} {
		reg, clock := testRegistry()
		parent, stop := context.WithTimeout(WithRegistry(t.Context(), reg), test.script)
		defer stop()
		ctx, cancel := WithCommandTimeout(parent, time.Second, context.DeadlineExceeded)
		defer cancel()
		upstream := &script{responses: []func(*http.Request) *http.Response{
			reply(http.StatusTooManyRequests, headers("Retry-After", strconv.Itoa(int(test.retryAfter.Seconds()))), ""),
		}}
		_, err := do(t, ctx, client(upstream, Options{Policy: GitLab}), http.MethodGet, "https://gitlab.test/api/v4/x", "", nil)
		if waited := len(clock.Slept()) == 1; waited != test.wait || (err == nil) != test.wait {
			t.Errorf("script deadline %v, Retry-After %v: slept %v, err %v", test.script, test.retryAfter, clock.Slept(), err)
		}
	}
}

func TestRateLimitHandlerIsCalledWhenGivingUp(t *testing.T) {
	reg, _ := testRegistry()
	var reported *scm.RateLimitError
	ctx := scm.WithRateLimitHandler(deadline(t, reg), func(err *scm.RateLimitError) { reported = err })
	upstream := &script{responses: []func(*http.Request) *http.Response{
		reply(http.StatusTooManyRequests, headers("Retry-After", "3600"), ""),
	}}
	_, err := do(t, ctx, client(upstream, Options{Policy: GitLab}), http.MethodGet, "https://gitlab.test/api/v4/x", "", nil)
	if limit := rateLimitError(t, err); reported == nil || !reported.RetryAt.Equal(limit.RetryAt) {
		t.Fatalf("reported %+v, returned %+v", reported, limit)
	}
}

func TestConcurrencyCap(t *testing.T) {
	reg, _ := testRegistry()
	reg.Limits = map[Policy]Limits{GitHub: {Concurrency: 2}}
	var inFlight, peak atomic.Int32
	release := make(chan struct{})
	upstream := roundTripFunc(func(*http.Request) (*http.Response, error) {
		n := inFlight.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		<-release
		inFlight.Add(-1)
		return response(200, nil, "{}"), nil
	})
	c := client(upstream, Options{Policy: GitHub})
	ctx := deadline(t, reg)
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if _, err := do(t, ctx, c, http.MethodGet, api, "a", nil); err != nil {
				t.Error(err)
			}
		})
	}
	// Another credential has its own slots.
	other := make(chan error, 1)
	go func() {
		_, err := do(t, ctx, client(roundTripFunc(func(*http.Request) (*http.Response, error) {
			return response(200, nil, "{}"), nil
		}), Options{Policy: GitHub}), http.MethodGet, api, "b", nil)
		other <- err
	}()
	if err := <-other; err != nil {
		t.Fatal(err)
	}
	for inFlight.Load() < 2 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	if peak.Load() != 2 {
		t.Fatalf("peak concurrency %d, want 2", peak.Load())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestIdleKeysAreEvicted(t *testing.T) {
	reg, clock := testRegistry()
	reg.MaxKeys = 4
	upstream := &script{responses: []func(*http.Request) *http.Response{
		reply(http.StatusTooManyRequests, headers("Retry-After", "3600"), ""),
	}}
	c := client(upstream, Options{Policy: GitLab})
	ctx := deadline(t, reg)
	// The first credential is blocked for an hour.
	if _, err := do(t, ctx, c, http.MethodGet, "https://gitlab.test/api/v4/x", "blocked", nil); !errors.Is(err, scm.ErrRateLimited) {
		t.Fatal(err)
	}
	for i := range 20 {
		if _, err := do(t, ctx, c, http.MethodGet, "https://gitlab.test/api/v4/x", fmt.Sprint(i), nil); err != nil {
			t.Fatal(err)
		}
	}
	// Each credential has an identity and an "api" key; only the cap and
	// the blocked credential's keys remain.
	if n := reg.Len(); n > reg.MaxKeys+2 {
		t.Fatalf("%d keys held", n)
	}
	before := upstream.count()
	if _, err := do(t, ctx, c, http.MethodGet, "https://gitlab.test/api/v4/x", "blocked", nil); !errors.Is(err, scm.ErrRateLimited) || upstream.count() != before {
		t.Fatalf("eviction lifted a limit: %v", err)
	}
	// After the idle TTL everything unblocked is dropped.
	clock.Sleep(context.Background(), 2*time.Hour)
	if _, err := do(t, ctx, c, http.MethodGet, "https://gitlab.test/api/v4/x", "late", nil); err != nil {
		t.Fatal(err)
	}
	if n := reg.Len(); n != 2 {
		t.Fatalf("%d keys after the TTL, want only the last request's", n)
	}
}

func TestRetryRequestsAFreshURL(t *testing.T) {
	reg, clock := testRegistry()
	ctx := deadline(t, reg)
	downloads := &script{responses: []func(*http.Request) *http.Response{
		reply(http.StatusTooManyRequests, headers("Retry-After", "2"), ""),
	}}
	c := client(downloads, Options{Policy: Generic, FailFast: true})
	redirects := 0
	err := Retry(ctx, func() error {
		redirects++
		_, err := do(t, ctx, c, http.MethodGet, fmt.Sprintf("https://blob.test/log?sig=%d", redirects), "", nil)
		return err
	})
	if err != nil || redirects != 2 || downloads.count() != 2 {
		t.Fatalf("err %v, %d redirects, %d downloads", err, redirects, downloads.count())
	}
	if got := downloads.requests[1].URL.RawQuery; got != "sig=2" {
		t.Fatalf("second download used %q", got)
	}
	if slept := clock.Slept(); len(slept) != 1 || slept[0] != 2*time.Second {
		t.Fatalf("slept %v", slept)
	}
}

func TestHeaderParsing(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	for value, want := range map[string]time.Duration{
		"120": 2 * time.Minute, "0": 0, " 7 ": 7 * time.Second,
		"Sat, 05 Dec 2026 12:01:00 GMT": time.Minute, "Sat, 05 Dec 2026 11:00:00 GMT": 0,
	} {
		if got, ok := retryAfter(headers("Retry-After", value), now); !ok || got != want {
			t.Errorf("Retry-After %q = %v, %v", value, got, ok)
		}
	}
	for _, value := range []string{"", "-1", "soon"} {
		if _, ok := retryAfter(headers("Retry-After", value), now); ok {
			t.Errorf("Retry-After %q parsed", value)
		}
	}
	h := http.Header{}
	h.Add("RateLimit", `"burst";r=40;t=1, "baseline";r=12;t=480`)
	h.Add("RateLimit-Policy", `"burst";q=50;w=1, "baseline";q=2000;w=600`)
	limit, ok := parseIETF(h)
	if !ok || limit.name != "baseline" || limit.remaining != 12 || limit.quota != 2000 || limit.reset != 8*time.Minute {
		t.Fatalf("parsed %+v", limit)
	}
	if !isMutation("  # c\n mutation M { x }") || isMutation("query { mutation }") {
		t.Fatal("mutation detection")
	}
}

func TestWrapLeavesTheCallersClientAlone(t *testing.T) {
	original := &http.Client{Transport: &script{}, Timeout: time.Minute}
	wrapped := Wrap(original, Options{Policy: GitHub})
	if _, ok := original.Transport.(*script); !ok || wrapped == original || wrapped.Timeout != time.Minute || !IsWrapped(wrapped) {
		t.Fatal("Wrap modified its argument or lost settings")
	}
	if again := Wrap(wrapped, Options{Policy: Generic}); again.Transport != wrapped.Transport {
		t.Fatal("Wrap wrapped twice")
	}
	if Wrap(nil, Options{}).Transport == nil {
		t.Fatal("nil client")
	}
}
