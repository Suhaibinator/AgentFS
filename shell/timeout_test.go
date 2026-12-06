package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
)

func TestTimeoutDuration(t *testing.T) {
	for s, want := range map[string]time.Duration{
		"0": 0, ".000m": 0, "1.": time.Second, "+.5s": time.Second / 2,
		"0.001m": 60 * time.Millisecond, "1.25h": 75 * time.Minute,
		".1d": 144 * time.Minute, ".000000000000000001d": 1,
		"9223372036.854775806s":     math.MaxInt64 - 1,
		"999999999999999999999999d": math.MaxInt64,
	} {
		if got, ok := timeoutDuration(s); !ok || got != want {
			t.Errorf("duration %q = %v, %v; want %v", s, got, ok, want)
		}
	}
	for _, s := range []string{"", ".", "s", "-1", "1ms", "1m2s", "NaN", "Inf", "1..2", "1 s"} {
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
		{"timeout", 125}, {"timeout 1", 125}, {"timeout --signal=TERM 1 true", 125},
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
