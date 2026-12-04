package githttp

import (
	"context"

	"github.com/Suhaibinator/AgentFS/scm"
)

const ancestryLogLimit = 256

// AncestorFromLog verifies ancestry using up to 256 commits from the advertised
// tip. The publisher reports a conflict if this bounded read cannot prove the
// prior write reached the branch.
func AncestorFromLog(log func(context.Context, string, int) ([]scm.Commit, error)) func(context.Context, string, string) (bool, error) {
	return func(ctx context.Context, ancestor, tip string) (bool, error) {
		commits, err := log(ctx, tip, ancestryLogLimit)
		if err != nil {
			return false, err
		}
		return IsAncestorInLog(ancestor, tip, commits), nil
	}
}

// IsAncestorInLog verifies ancestry from explicit parent links, independent
// of commit ordering. A partial log that omits the connecting path cannot
// establish ancestry.
func IsAncestorInLog(ancestor, tip string, commits []scm.Commit) bool {
	if !validOID(ancestor) || !validOID(tip) {
		return false
	}
	parents := make(map[string][]string, len(commits))
	for _, commit := range commits {
		parents[commit.ID] = commit.Parents
	}
	queue := []string{tip}
	visited := make(map[string]bool, len(commits))
	for len(queue) > 0 {
		id := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if id == ancestor {
			return true
		}
		if visited[id] {
			continue
		}
		visited[id] = true
		queue = append(queue, parents[id]...)
	}
	return false
}
