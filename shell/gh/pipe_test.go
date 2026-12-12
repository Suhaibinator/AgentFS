package gh

import (
	"net/http"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/Suhaibinator/AgentFS/internal/ratelimit"
	"github.com/Suhaibinator/AgentFS/scm/github"
)

type stalledTransport struct{}

func (stalledTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	<-req.Context().Done()
	return nil, req.Context().Err()
}

func TestGhTimeoutIsSilent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newTestEnv(t)
		e.ctx = ratelimit.WithRegistry(e.ctx, ratelimit.NewRegistry())
		provider, err := github.New(e.server.APIURL, "test", &http.Client{Transport: stalledTransport{}})
		if err != nil {
			t.Fatal(err)
		}
		e.provider = provider
		e.expect("timeout 1 gh pr list", "", "", 124)
		e.expect("timeout 1 gh auth status 2>/report || cat /report", "", "", 0)
	})
}

// gh into a reader that stops early ends as a utility does: without a
// diagnostic, and with status 141 for pipefail to show.
func TestGhIntoHeadReportsNothing(t *testing.T) {
	e := newTestEnv(t)
	pull := e.server.AddPull(e.repo, "feature", "Feature", "body")
	pull.Diff = "diff --git a/x b/x\n" + strings.Repeat("+added line of the diff\n", 10000)

	out, errOut, code := e.run(`gh pr diff 1 | head -n 2`)
	if out != "diff --git a/x b/x\n+added line of the diff\n" || errOut != "" || code != 0 {
		t.Fatalf("stdout %q, stderr %q, status %d", out, errOut, code)
	}
	out, errOut, code = e.run(`set -o pipefail; gh pr diff 1 | head -n 1; echo "status $?"; gh pr diff 1 | wc -l`)
	if out != "diff --git a/x b/x\nstatus 141\n10001\n" || errOut != "" || code != 0 {
		t.Fatalf("stdout %q, stderr %q, status %d", out, errOut, code)
	}
}
