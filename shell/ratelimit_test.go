package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

// A provider rate limit that could not be waited out stops the script and
// reaches the caller, even when the command reports errors itself and
// carries on, as cat does for an unreadable file.
func TestRateLimitStopsTheScript(t *testing.T) {
	limit := &scm.RateLimitError{Provider: "GitHub", Host: "api.github.com", Resource: "core", Status: 403, RetryAt: time.Now().Add(time.Hour)}
	engine := New()
	engine.Commands["limited"] = func(ctx context.Context, c *Call) error {
		scm.ReportRateLimit(ctx, limit)
		fmt.Fprintln(c.Stderr, "limited:", limit)
		return Exit(1)
	}
	workspace, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	for _, script := range []string{"limited; echo after", "echo x | limited | cat; echo after", "v=$(limited); echo after"} {
		stdout.Reset()
		_, err := engine.Run(context.Background(), workspace, script, &stdout, &stderr)
		if !errors.Is(err, scm.ErrRateLimited) || err != error(limit) || bytes.Contains(stdout.Bytes(), []byte("after")) {
			t.Fatalf("%s: err %v, stdout %q", script, err, stdout.String())
		}
	}
}
