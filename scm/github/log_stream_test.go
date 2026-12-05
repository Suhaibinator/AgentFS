package github_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/internal/fakegithub"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/vfs"
)

// git log | head reads one page of history, however long the history is: a
// constant number of requests, not one that grows with the repository.
func TestGitLogIntoHeadReadsOnePageOfHistory(t *testing.T) {
	// GitHub returns at most 100 commits a page. The fake serves its pages
	// whatever size is asked for.
	const pageSize = 100
	for _, pages := range []int{3, 30} {
		t.Run(fmt.Sprintf("%d commits", pages*pageSize), func(t *testing.T) {
			server, provider := fakeForge(t)
			server.AddRepo("octo", "hello")
			sha := func(n int) string { return fmt.Sprintf("%012x%028x", n+1, 0) }
			history := make([]string, pages)
			for page := range history {
				var commits []map[string]any
				for i := range pageSize {
					n := page*pageSize + i
					commit := map[string]any{
						"sha":    sha(n),
						"commit": map[string]any{"message": fmt.Sprintf("change %d", n), "author": map[string]any{"name": "Mona", "email": "mona@example.com", "date": "2024-01-02T03:04:05Z"}},
					}
					if n+1 < pages*pageSize {
						commit["parents"] = []map[string]any{{"sha": sha(n + 1)}}
					}
					commits = append(commits, commit)
				}
				encoded, err := json.Marshal(commits)
				if err != nil {
					t.Fatal(err)
				}
				history[page] = string(encoded)
			}
			server.SetAPIFixture("/repos/octo/hello/commits", fakegithub.APIFixture{Pages: history})

			state := vfs.NewState()
			state.Mounts["/hello"] = vfs.Mount{Provider: "github", Repository: "octo/hello", Commit: sha(0), Branch: "main"}
			state.Cwd = "/hello"
			workspace, err := vfs.Open(state, map[string]scm.Provider{"github": provider})
			if err != nil {
				t.Fatal(err)
			}
			run := func(script string) (string, int) {
				t.Helper()
				server.ResetRequests()
				var out, diagnostic bytes.Buffer
				status, err := shell.New().Run(context.Background(), workspace, script, &out, &diagnostic)
				if err != nil || status != 0 || diagnostic.Len() != 0 {
					t.Fatalf("%q: status %d, error %v, stderr %q", script, status, err, diagnostic.String())
				}
				requests := 0
				for _, request := range server.Requests() {
					if strings.HasSuffix(request.Path, "/repos/octo/hello/commits") {
						requests++
					}
				}
				return out.String(), requests
			}

			want := fmt.Sprintf("%s change 0\n%s change 1\n%s change 2\n", sha(0)[:12], sha(1)[:12], sha(2)[:12])
			for _, script := range []string{`git log --oneline | head -3`, `git log --oneline | head -n 3 | cat`, `git log --oneline | { head -n 3; }`} {
				if out, requests := run(script); out != want || requests != 1 {
					t.Errorf("%q made %d history requests and printed %q, want 1 request and %q", script, requests, out, want)
				}
			}
			if out, requests := run(`git log | head -n 1`); out != "commit "+sha(0)+"\n" || requests != 1 {
				t.Errorf("git log | head -n 1 made %d history requests and printed %q", requests, out)
			}
			// A reader that wants the whole history still gets all of it.
			out, requests := run(`git log --oneline | tail -n 1`)
			if last := pages*pageSize - 1; out != fmt.Sprintf("%s change %d\n", sha(last)[:12], last) || requests <= pages {
				t.Errorf("git log --oneline | tail -n 1 made %d history requests and printed %q", requests, out)
			}
		})
	}
}
