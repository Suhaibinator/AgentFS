package agentfs_test

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/Suhaibinator/AgentFS"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/session"
	"github.com/Suhaibinator/AgentFS/vfs"
)

func ExampleService_Exec() {
	ctx := context.Background()
	provider := scm.NewMemory()
	commit, err := provider.Seed("acme/backend", "main", map[string][]byte{
		"README.md": []byte("TODO update the docs\n"),
	})
	if err != nil {
		panic(err)
	}
	storage := session.NewMemory()
	service := agentfs.Service{
		Heads:       storage,
		Attachments: storage,
		Providers: func(context.Context, session.Scope) (map[string]scm.Provider, error) {
			return map[string]scm.Provider{"local": provider}, nil
		},
		InitialState: func(context.Context, session.Scope) (*vfs.State, error) {
			state := vfs.NewState()
			state.Mounts["/backend"] = vfs.Mount{
				Provider: "local", Repository: "acme/backend", Commit: commit, Branch: "main",
			}
			return state, nil
		},
	}
	scope := session.Scope{SessionID: 1, OwnerID: 1}
	run := func(key string, request agentfs.Request) agentfs.Result {
		result, err := service.Exec(ctx, scope, key, request)
		if err != nil {
			panic(err)
		}
		if result.ExitCode != 0 {
			panic(result.Output)
		}
		return result
	}

	first := run("search", agentfs.Request{
		Command:       "cd /backend && rg -n TODO README.md",
		OutputOptions: agentfs.OutputOptions{Limit: 6},
	})
	next := run("page", agentfs.Request{
		OutputID:      first.OutputID,
		OutputOptions: agentfs.OutputOptions{Offset: first.NextOffset},
	})
	fmt.Print(first.Output, next.Output)
	fmt.Print(run("cwd", agentfs.Request{Command: "pwd"}).Output)
	// Output:
	// 1:TODO update the docs
	// /backend
}

func ExampleService_ExecJSON() {
	storage := session.NewMemory()
	service := agentfs.Service{Heads: storage, Attachments: storage}
	scope := session.Scope{SessionID: 1, OwnerID: 1}
	args := []byte(`{"command":"pwd","stream":"stdout"}`)
	body, isError, err := service.ExecJSON(context.Background(), scope, "tool-call-1", args)
	if err != nil {
		panic(err)
	}
	var result agentfs.Result
	if err := json.Unmarshal(body, &result); err != nil {
		panic(err)
	}
	fmt.Println(isError, result.Stream)
	fmt.Print(result.Output)
	// Output:
	// false stdout
	// /
}
