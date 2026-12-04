package githttp

import (
	"context"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
)

func TestAncestorFromLogRequiresConnectedParentLinks(t *testing.T) {
	tip := strings.Repeat("1", 40)
	ancestor := strings.Repeat("2", 40)
	merge := strings.Repeat("3", 40)
	unrelated := strings.Repeat("4", 40)
	check := AncestorFromLog(func(_ context.Context, gotTip string, limit int) ([]scm.Commit, error) {
		if gotTip != tip || limit != 256 {
			t.Fatalf("log called at %q with limit %d", gotTip, limit)
		}
		return []scm.Commit{
			{ID: tip, Parents: []string{merge}},
			{ID: unrelated},
			{ID: merge, Parents: []string{ancestor}},
		}, nil
	})
	for _, item := range []struct {
		candidate string
		want      bool
	}{
		{candidate: ancestor, want: true},
		{candidate: unrelated, want: false},
	} {
		got, err := check(context.Background(), item.candidate, tip)
		if err != nil || got != item.want {
			t.Errorf("check(%q) = %v, %v, want %v", item.candidate, got, err, item.want)
		}
	}
}
