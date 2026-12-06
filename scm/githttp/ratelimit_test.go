package githttp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/internal/ratelimit"
	"github.com/Suhaibinator/AgentFS/scm"
)

// cannedRemote serves a receive-pack advertisement and an "ok" report,
// after the scripted failures.
type cannedRemote struct {
	parent   string
	failures map[string][]*http.Response // by method
	requests map[string]int
	bodies   []int
}

func (r *cannedRemote) RoundTrip(req *http.Request) (*http.Response, error) {
	pkt := func(line string) string { return fmt.Sprintf("%04x%s", len(line)+4, line) }
	if req.Body != nil {
		data, _ := io.ReadAll(req.Body)
		req.Body.Close()
		if req.Method == http.MethodPost {
			r.bodies = append(r.bodies, len(data))
		}
	}
	r.requests[req.Method]++
	if queue := r.failures[req.Method]; len(queue) > 0 {
		r.failures[req.Method] = queue[1:]
		return queue[0], nil
	}
	if req.Method == http.MethodGet {
		advertisement := pkt("# service=git-receive-pack\n") + "0000" + pkt(r.parent+" refs/heads/main\x00report-status\n") + "0000"
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/x-git-receive-pack-advertisement"}},
			Body: io.NopCloser(strings.NewReader(advertisement))}, nil
	}
	report := pkt("unpack ok\n") + pkt("ok refs/heads/main\n") + "0000"
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/x-git-receive-pack-result"}},
		Body: io.NopCloser(strings.NewReader(report))}, nil
}

func tooMany(retryAfter string) *http.Response {
	header := http.Header{"Content-Type": {"text/plain"}}
	if retryAfter != "" {
		header.Set("Retry-After", retryAfter)
	}
	return &http.Response{StatusCode: http.StatusTooManyRequests, Header: header, Body: io.NopCloser(strings.NewReader("Too Many Requests"))}
}

func TestPublishHonoursRateLimits(t *testing.T) {
	const parent = "1111111111111111111111111111111111111111"
	changes := []scm.Change{{Path: "a.txt", Data: []byte("a\n"), Mode: 0o644}}
	for _, test := range []struct {
		name     string
		failures map[string][]*http.Response
		posts    int
		check    func(error) bool
	}{
		{"discovery 429 waited out", map[string][]*http.Response{http.MethodGet: {tooMany("1")}}, 1,
			func(err error) bool { return err == nil }},
		{"receive-pack 429 resent", map[string][]*http.Response{http.MethodPost: {tooMany("1")}}, 2,
			func(err error) bool { return err == nil }},
		{"discovery 429 beyond the deadline", map[string][]*http.Response{http.MethodGet: {tooMany("600")}}, 0,
			func(err error) bool { return errors.Is(err, scm.ErrRateLimited) && !errors.Is(err, scm.ErrUnsupported) }},
		{"receive-pack 429 beyond the deadline", map[string][]*http.Response{http.MethodPost: {tooMany("600")}}, 1,
			func(err error) bool { return errors.Is(err, scm.ErrRateLimited) && !errors.Is(err, ErrUnconfirmed) }},
		{"receive-pack blocked", map[string][]*http.Response{http.MethodPost: {{StatusCode: 429,
			Header: http.Header{"Content-Type": {"text/plain"}}, Body: io.NopCloser(strings.NewReader("Your IP address has been blocked."))}}}, 1,
			func(err error) bool {
				return err != nil && !errors.Is(err, ErrUnconfirmed) && strings.Contains(err.Error(), "blocked")
			}},
		{"receive-pack 502 stays unconfirmed", map[string][]*http.Response{http.MethodPost: {{StatusCode: 502,
			Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}}}, 1,
			func(err error) bool { return errors.Is(err, ErrUnconfirmed) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			remote := &cannedRemote{parent: parent, failures: test.failures, requests: map[string]int{}}
			publisher, err := New(Config{
				CloneURL: "https://git.example.test/fixture.git", Client: &http.Client{Transport: remote},
				AuthorName: "Fixture", AuthorEmail: "fixture@example.test",
				ListTree: func(context.Context, string, string) ([]TreeEntry, error) { return nil, nil },
			})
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
			_, err = publisher.Publish(ctx, "main", parent, changes, "update")
			if !test.check(err) || remote.requests[http.MethodPost] != test.posts {
				t.Fatalf("err %v, %d posts, slept %v", err, remote.requests[http.MethodPost], slept)
			}
			if err == nil && len(slept) != 1 {
				t.Fatalf("slept %v, want one wait", slept)
			}
			if test.posts == 2 && remote.bodies[0] != remote.bodies[1] {
				t.Fatalf("resent pack of %d bytes, first was %d", remote.bodies[1], remote.bodies[0])
			}
		})
	}
}
