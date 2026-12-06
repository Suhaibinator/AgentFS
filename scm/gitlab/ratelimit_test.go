package gitlab_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/internal/ratelimit"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/gitlab"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// The provider waits out a short 429 and reports a long one typed.
func TestProviderHonoursRateLimits(t *testing.T) {
	requests := 0
	retryAfter := "1"
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		if requests == 1 || retryAfter == "600" {
			return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": {retryAfter}, "Content-Type": {"text/plain"}},
				Body: io.NopCloser(strings.NewReader("Retry later\n"))}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"default_branch":"main","id":"1111111111111111111111111111111111111111","parent_ids":[]}`))}, nil
	})}
	provider, err := gitlab.New("https://gitlab.test/api/v4", "token", client)
	if err != nil {
		t.Fatal(err)
	}
	reg := ratelimit.NewRegistry()
	now := time.Now()
	var slept []time.Duration
	reg.Now = func() time.Time { return now }
	reg.Sleep = func(ctx context.Context, d time.Duration) error {
		now = now.Add(d)
		slept = append(slept, d)
		return nil
	}
	ctx, cancel := context.WithTimeout(ratelimit.WithRegistry(context.Background(), reg), 30*time.Second)
	defer cancel()
	if _, err := provider.Resolve(ctx, "group/project", "HEAD"); err != nil || len(slept) != 1 || slept[0] != time.Second {
		t.Fatalf("Resolve: %v after %d requests, slept %v", err, requests, slept)
	}
	retryAfter = "600"
	before := requests
	if _, err := provider.Resolve(ctx, "group/project", "HEAD"); !errors.Is(err, scm.ErrRateLimited) || requests != before+1 {
		t.Fatalf("Resolve: %v after %d requests", err, requests)
	}
	// The key stays blocked: nothing more is sent.
	if _, err := provider.Resolve(ctx, "group/project", "HEAD"); !errors.Is(err, scm.ErrRateLimited) || requests != before+1 {
		t.Fatalf("blocked Resolve: %v after %d requests", err, requests)
	}
}
