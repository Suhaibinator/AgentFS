package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Suhaibinator/AgentFS/internal/ratelimit"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

func TestTimeoutDuration(t *testing.T) {
	// Checked against GNU coreutils 9.7 timeout, which reads DURATION with
	// strtod.
	for s, want := range map[string]time.Duration{
		"0": 0, ".000m": 0, "1.": time.Second, "+.5s": time.Second / 2,
		"0.001m": 60 * time.Millisecond, "1.25h": 75 * time.Minute,
		".1d": 144 * time.Minute, ".000000000000000001d": 1,
		"9223372036.854775806s": math.MaxInt64 - 1, "999999999999999999999999d": math.MaxInt64,
		"1e1": 10 * time.Second, "1E-1": time.Second / 10, ".5e1s": 5 * time.Second,
		"1.e1": 10 * time.Second, "1e+1m": 10 * time.Minute, "1e-0": time.Second, "00010": 10 * time.Second,
		"1e400": math.MaxInt64, "1e-400": 1, "1e99999999999999999999": math.MaxInt64, "1e-99999999999999999999": 1,
		"inf": math.MaxInt64, "INF": math.MaxInt64, "Infinity": math.MaxInt64, "infs": math.MaxInt64, "infinitym": math.MaxInt64,
		"-0": 0, "-0.0": 0, "-0e5": 0, "-.0": 0, "-0x0": 0,
		" 1": time.Second, "\t\n1": time.Second,
		"0x10": 16 * time.Second, "0x1p-2": time.Second / 4, "0x1.8": 3 * time.Second / 2, "0x1.8p1d": 3 * 24 * time.Hour,
		"0x1d": 29 * time.Second, "0x1e": 30 * time.Second, "0X.8": time.Second / 2, "0x1P1": 2 * time.Second,
	} {
		if got, ok := timeoutDuration(s); !ok || got != want {
			t.Errorf("duration %q = %v, %v; want %v", s, got, ok, want)
		}
	}
	for _, s := range []string{
		"", ".", "s", "-1", "-1e-9", "-inf", "1ms", "1m2s", "NaN", "nan", "nans", "1..2", "1 s", "1 ", "- 1",
		"1e", "1e+", "1es", "infx", "0x", "0xg", "0x.p1", "1_0", "0b1", "1/2", ".e1", "e1", "1ee1", "+-1", "++1",
	} {
		if _, ok := timeoutDuration(s); ok {
			t.Errorf("accepted invalid duration %q", s)
		}
	}
}

func TestTimeoutUsageAndLookup(t *testing.T) {
	for _, tc := range []struct {
		script string
		status int
	}{
		{"timeout", 125}, {"timeout 1", 125}, {"timeout --signal=TERM 1 true", 125}, {"timeout -0 true", 125},
		{"timeout -- 1 --bad", 127}, {"timeout 1 ./a.txt", 126},
		{"timeout 1 ./missing", 127}, {"f() { true; }; timeout 1 f", 127},
		{"timeout 1 cd /", 127}, {"timeout 1 export X=1", 127},
	} {
		status, stdout, stderr := runScript(t, syntaxWorkspace(t), tc.script)
		if status != tc.status || stdout != "" || !strings.Contains(stderr, "timeout:") {
			t.Errorf("%q: status %d, stdout %q, stderr %q", tc.script, status, stdout, stderr)
		}
	}
}

func TestTimeoutScope(t *testing.T) {
	for _, tc := range []struct {
		script, stdout string
		status         int
		wantErr        error
	}{
		{"timeout 1 hold", "partial\n", 124, nil},
		{"timeout 1 interrupted || echo $?", "124\n", 0, nil},
		{"timeout 5 timeout 1 hold || echo $?", "partial\n124\n", 0, nil},
		{"timeout 1 timeout 5 hold >file; echo $?; cat file", "124\npartial\n", 0, nil},
		{"set -e; timeout 1 hold; echo unreachable", "partial\n", 124, nil},
		{"set -o pipefail; timeout 1 hold | cat", "partial\n", 124, nil},
		{"timeout 1 hold | cat", "partial\n", 0, nil},
		{"timeout 0 hold || echo unreachable", "partial\n", 1, ErrExecutionLimit},
		{"timeout 100 hold || echo unreachable", "partial\n", 1, ErrExecutionLimit},
		{"timeout 5 cancel || echo unreachable", "", 1, context.Canceled},
		{"timeout 5 limited || echo unreachable", "", 1, scm.ErrRateLimited},
		// A pipeline inside the timed command ends where it is: cat would
		// only read after the deadline. Flush gives it its turn in time.
		{`echo 'hold | cat; echo unreachable' >w; timeout 1 find a.txt -exec . w \; ; echo $?`, "124\n", 0, nil},
		{`echo 'flushed | cat; echo unreachable' >w; timeout 1 find a.txt -exec . w \; ; echo $?`, "partial\n124\n", 0, nil},
	} {
		t.Run(tc.script, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				engine := New()
				engine.Commands["hold"] = func(ctx context.Context, c *Call) error {
					if err := writeText(c.Stdout, "partial\n"); err != nil {
						return err
					}
					<-ctx.Done()
					return ctx.Err()
				}
				engine.Commands["flushed"] = func(ctx context.Context, c *Call) error {
					if err := writeText(c.Stdout, "partial\n"); err != nil {
						return err
					}
					if err := c.Flush(); err != nil {
						return err
					}
					<-ctx.Done()
					return ctx.Err()
				}
				engine.Commands["cancel"] = func(ctx context.Context, _ *Call) error {
					cancel()
					return ctx.Err()
				}
				engine.Commands["interrupted"] = func(ctx context.Context, _ *Call) error {
					<-ctx.Done()
					return context.Canceled
				}
				engine.Commands["limited"] = func(ctx context.Context, _ *Call) error {
					scm.ReportRateLimit(ctx, &scm.RateLimitError{Provider: "test"})
					return ctx.Err()
				}
				var out, diag bytes.Buffer
				status, err := engine.Run(ctx, syntaxWorkspace(t), tc.script, &out, &diag)
				if status != tc.status || !errors.Is(err, tc.wantErr) || out.String() != tc.stdout || diag.Len() != 0 {
					t.Fatalf("status %d, error %v, stdout %q, stderr %q", status, err, &out, &diag)
				}
			})
		})
	}
}

func TestTimeoutBlockedWriter(t *testing.T) {
	for _, tc := range []struct {
		name string
		data string
	}{
		{"write", strings.Repeat("x", pipeCapacity+1)},
		{"flush", "page\n"},
	} {
		for _, scope := range []string{"simple", "inner command", "enclosing command"} {
			t.Run(tc.name+"/"+scope, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					engine := New()
					var timerDone <-chan struct{}
					var writeErr error
					engine.Commands["writer"] = func(ctx context.Context, c *Call) error {
						timerDone = ctx.Done()
						if writeErr = writeText(c.Stdout, tc.data); writeErr == nil {
							writeErr = c.Flush()
						}
						return writeErr
					}
					engine.Commands["handoff"] = func(_ context.Context, c *Call) error {
						// Let the timer expire, then hand off to the scheduler
						// while the writer's pipe still contains all its data.
						<-timerDone
						if err := writeText(c.Stdout, "handoff\n"); err != nil {
							return err
						}
						if err := c.Flush(); err != nil {
							return err
						}
						if !errors.Is(writeErr, context.DeadlineExceeded) {
							t.Errorf("suspended writer error at handoff = %v", writeErr)
						}
						return nil
					}
					writer := `{ timeout 1 writer || echo $? >&2; echo after; }`
					switch scope {
					case "inner command":
						writer = "{ true | " + writer + "; }"
					case "enclosing command":
						writer = `echo 'true | writer' >worker; { timeout 1 find a.txt -exec . worker \; || echo $? >&2; echo after; }`
					}
					var out, diag bytes.Buffer
					status, err := engine.Run(t.Context(), syntaxWorkspace(t),
						writer+" | { handoff; wc -c; } | cat", &out, &diag)
					want := fmt.Sprintf("handoff\n%d\n", min(pipeCapacity, len(tc.data))+len("after\n"))
					if err != nil || status != 0 || out.String() != want || diag.String() != "124\n" {
						t.Fatalf("status %d, error %v, stdout %q, stderr %q", status, err, &out, &diag)
					}
				})
			})
		}
	}
}

func TestTimeoutBlockedReader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		engine := New()
		var timerDone <-chan struct{}
		engine.Commands["feed"] = func(_ context.Context, c *Call) error {
			if err := writeText(c.Stdout, "first\n"); err != nil {
				return err
			}
			if err := c.Flush(); err != nil {
				return err
			}
			<-timerDone
			return writeText(c.Stdout, "second\n")
		}
		engine.Commands["collect"] = func(ctx context.Context, c *Call) error {
			timerDone = ctx.Done()
			data, err := io.ReadAll(c.Stdin)
			if string(data) != "first\n" || !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("timed read = %q, %v", data, err)
			}
			return err
		}
		var out, diag bytes.Buffer
		status, err := engine.Run(t.Context(), syntaxWorkspace(t),
			"feed | { timeout 1 collect || echo $?; cat; }", &out, &diag)
		if err != nil || status != 0 || out.String() != "124\nsecond\n" || diag.Len() != 0 {
			t.Fatalf("status %d, error %v, stdout %q, stderr %q", status, err, &out, &diag)
		}
	})
}

type slowAppendProvider struct {
	scm.Provider
	delay time.Duration
}

func (p slowAppendProvider) ReadFile(ctx context.Context, repo, commit, path string) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(p.delay):
		return p.Provider.ReadFile(ctx, repo, commit, path)
	}
}

func TestTimeoutAppend(t *testing.T) {
	for _, tc := range []struct {
		script  string
		delay   time.Duration
		elapsed time.Duration
		data    string
	}{
		{"timeout 1 echo late >>file.txt || echo recovered-$?", time.Minute, time.Second, "base\n"},
		{"true | timeout 1 echo late >>file.txt || echo recovered-$?", 3 * time.Second, time.Second, "base\n"},
		// A later command can retry the append through the same redirect.
		{"{ timeout 1 echo late || echo recovered-$? >&2; echo after; } >>file.txt", 3 * time.Second, 4 * time.Second, "base\nafter\n"},
		{"{ true | timeout 1 echo late || echo recovered-$? >&2; echo after; } >>file.txt", 3 * time.Second, 4 * time.Second, "base\nafter\n"},
	} {
		t.Run(tc.script, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				base, provider, _ := gitFixture(t)
				files, err := vfs.Open(base.State, map[string]scm.Provider{"memory": slowAppendProvider{provider, tc.delay}})
				if err != nil {
					t.Fatal(err)
				}
				var output bytes.Buffer
				start := time.Now()
				status, err := New().Run(t.Context(), files, tc.script, &output, &output)
				elapsed := time.Since(start)
				if err != nil || status != 0 || elapsed != tc.elapsed || output.String() != "recovered-124\n" {
					t.Fatalf("status %d, error %v after %v, output %q", status, err, elapsed, &output)
				}
				if data, err := base.ReadFile(t.Context(), "file.txt"); err != nil || string(data) != tc.data {
					t.Fatalf("file %q, error %v, want %q", data, err, tc.data)
				}
			})
		})
	}
}

func TestTimeoutDirectOutput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var out, diag bytes.Buffer
		writer := seqTestWriter(func(p []byte) (int, error) {
			if out.Len() == 0 {
				time.Sleep(2 * time.Second)
			}
			return out.Write(p)
		})
		status, err := New().Run(t.Context(), syntaxWorkspace(t), "timeout 1 ls -1 || echo recovered-$?", writer, &diag)
		if err != nil || status != 0 || out.String() != "a.txt\nrecovered-124\n" || diag.Len() != 0 {
			t.Fatalf("status %d, error %v, output %q, diagnostic %q", status, err, &out, &diag)
		}
	})
}

// A rate limit that the script could wait out, but the timed command cannot,
// ends the command with status 124 at its deadline rather than stopping the
// whole script for the host to replay.
func TestTimeoutRateLimitWait(t *testing.T) {
	for _, tc := range []struct {
		script, retryAfter, stdout string
		elapsed                    time.Duration
		requests, status           int
		wantErr                    error
		clientTimeout              time.Duration
	}{
		{"timeout 2 push || echo retry-later", "3", "retry-later\n", 2 * time.Second, 1, 0, nil, 0},
		{"timeout 2 timeout 1 push", "3", "", time.Second, 1, 124, nil, 0},
		{"timeout 5 push", "3", "pushed\n", 3 * time.Second, 2, 0, nil, 0},
		{"push", "3", "pushed\n", 3 * time.Second, 2, 0, nil, 0},
		{"timeout 2 push || echo unreachable", "600", "", 0, 1, 1, scm.ErrRateLimited, 0},
		{"timeout 2 push || echo unreachable", "29", "", 0, 1, 1, scm.ErrRateLimited, 0},
		{"push || echo unreachable", "3", "", 0, 1, 1, scm.ErrRateLimited, time.Second},
		{"timeout 2 push || echo unreachable", "3", "", 0, 1, 1, scm.ErrRateLimited, time.Second},
	} {
		t.Run(tc.script+" after "+tc.retryAfter, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				reg, requests := ratelimit.NewRegistry(), 0
				client := ratelimit.Wrap(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					requests++
					resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody}
					if requests == 1 {
						resp.StatusCode = http.StatusTooManyRequests
						resp.Header.Set("Retry-After", tc.retryAfter)
					}
					return resp, nil
				})}, ratelimit.Options{Policy: ratelimit.GitLab})
				client.Timeout = tc.clientTimeout
				engine := New()
				engine.Commands["push"] = func(ctx context.Context, c *Call) error {
					req, err := http.NewRequestWithContext(ratelimit.WithRegistry(ctx, reg), http.MethodPost, "https://gitlab.test/api/v4/projects/1/repository/commits", http.NoBody)
					if err != nil {
						return err
					}
					resp, err := client.Do(req)
					if err != nil {
						return err
					}
					resp.Body.Close()
					return writeText(c.Stdout, "pushed\n")
				}
				start := time.Now()
				var out, diag bytes.Buffer
				status, err := engine.Run(t.Context(), syntaxWorkspace(t), tc.script, &out, &diag)
				if tc.clientTimeout > 0 {
					limit, ok := errors.AsType[*scm.RateLimitError](err)
					if !ok || !limit.RetryAt.Equal(start.Add(3*time.Second)) {
						t.Fatalf("expected a rate limit with the original retry time, got %v", err)
					}
				}
				if status != tc.status || !errors.Is(err, tc.wantErr) || (tc.wantErr == nil) != (err == nil) ||
					out.String() != tc.stdout || tc.wantErr == nil && diag.Len() != 0 || requests != tc.requests || time.Since(start) != tc.elapsed {
					t.Fatalf("status %d, error %v, stdout %q, stderr %q, %d requests after %v",
						status, err, &out, &diag, requests, time.Since(start))
				}
			})
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
