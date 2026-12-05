package agentfs_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS"
	"github.com/Suhaibinator/AgentFS/internal/fakegithub"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/github"
	"github.com/Suhaibinator/AgentFS/session"
	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/shell/gh"
	"github.com/Suhaibinator/AgentFS/vfs"
)

// TestGHThroughServiceIsRetrySafe runs gh through the service, interrupts
// the first attempt after a remote comment is posted and before the receipt
// is stored, and checks that the retry recognizes the comment instead of
// posting it again: the service gives both attempts the same invocation
// identity and prepare time.
func TestGHThroughServiceIsRetrySafe(t *testing.T) {
	server := fakegithub.New(t)
	server.SetNow(time.Now())
	repo := server.AddRepo("octo", "hello")
	server.AddIssue(repo, "Bug", "")
	provider, err := github.New(server.APIURL, fakegithub.Token, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	newWorker := func(store *session.Memory, attachments session.Attachments) *agentfs.Service {
		engine := shell.New()
		gh.Register(engine, gh.Config{})
		// A stand-in for gh issue comment until group G3 implements it.
		engine.Commands["comment-once"] = func(ctx context.Context, call *shell.Call) error {
			target := &gh.Repo{Host: "github.com", Owner: "octo", Name: "hello", Forge: provider}
			c, err := gh.CreateCommentOnce(ctx, &gh.Invocation{Config: &gh.Config{}}, target, 1, call.Args[0])
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(call.Stdout, c.URL)
			return err
		}
		return &agentfs.Service{
			Heads: store, Attachments: attachments, Shell: engine, MaxOutputBytes: agentfs.MinMaxOutputBytes,
			Providers: func(context.Context, session.Scope) (map[string]scm.Provider, error) {
				return map[string]scm.Provider{"github": provider}, nil
			},
			InitialState: func(context.Context, session.Scope) (*vfs.State, error) {
				state := vfs.NewState()
				state.Mounts["/repo"] = vfs.Mount{Provider: "github", Repository: "octo/hello", Commit: strings.Repeat("a", 40), Branch: "main"}
				return state, nil
			},
		}
	}
	store := session.NewMemory()
	scope := session.Scope{OwnerID: 1, SessionID: 2}
	req := agentfs.Request{Command: "cd /repo && comment-once hello && comment-once hello && gh auth status"}
	first := newWorker(store, &interruptedAttachments{Attachments: store, interrupt: true})
	if _, err := first.Exec(context.Background(), scope, "k", req); err == nil {
		t.Fatal("expected storage interruption")
	}
	if n := server.Count("POST", "/repos/octo/hello/issues/1/comments"); n != 2 {
		t.Fatalf("first attempt posted %d comments", n)
	}
	result := execRequest(t, newWorker(store, store), scope, "k", req)
	if result.ExitCode != 0 || !strings.Contains(result.Output, "Logged in to github.com account monalisa") {
		t.Fatalf("retry: %+v", result)
	}
	if n := server.Count("POST", "/repos/octo/hello/issues/1/comments"); n != 2 {
		t.Fatalf("retry posted again: %d comments", n)
	}
	// A new invocation with the same script posts again.
	execRequest(t, newWorker(store, store), scope, "k2", req)
	if n := server.Count("POST", "/repos/octo/hello/issues/1/comments"); n != 4 {
		t.Fatalf("new invocation: %d comments", n)
	}
}
