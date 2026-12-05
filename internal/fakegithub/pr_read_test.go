package fakegithub

// Owner: G1 (pr-read). The fake's pull request read handlers.

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestPullRequestSelection(t *testing.T) {
	query := `query PullRequestList($owner: String!) { repository(owner: $owner) { pullRequests(first: 1) { nodes { ...pr } } } }
fragment pr on PullRequest{number,title,author{login,...on User{id,name}},labels(first:100){nodes{name},totalCount},statusCheckRollup:commits(last:1){nodes{commit{oid}}}}
fragment prWithReviews on PullRequest{...pr,reviewDecision,latestReviews(first:100){nodes{state}}}
fragment other on Issue{nope}`
	got := PullRequestSelection(query)
	want := []string{"number", "title", "author", "labels", "statusCheckRollup", "reviewDecision", "latestReviews"}
	if !slices.Equal(got, want) {
		t.Errorf("selection = %q, want %q", got, want)
	}
	if _, err := selectPull(map[string]any{"number": 1}, []string{"number", "bogus"}); err == nil ||
		!strings.Contains(err.Error(), "Field 'bogus' doesn't exist on type 'PullRequest'") {
		t.Errorf("unknown field error = %v", err)
	}
}

func graphQL(t *testing.T, s *Server, query string, variables map[string]any) map[string]any {
	t.Helper()
	body, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		t.Fatal(err)
	}
	resp, data := do(t, s, "POST", s.APIURL+"/graphql", Token, string(body))
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, data)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(data), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPullRequestReadHandlers(t *testing.T) {
	s := New(t)
	repo := s.AddRepo("octo", "hello")
	one := s.AddPull(repo, "feature", "Feature", "body text")
	one.Labels = []string{"bug"}
	two := s.AddPull(repo, "fix", "Fix", "")
	two.Author, two.Draft, two.ReviewRequests = "hubot", true, []string{"monalisa"}
	other := s.AddRepo("evil", "x")
	s.AddPull(other, "leak", "Leak", "")

	list := graphQL(t, s, `query PullRequestList($owner: String!, $repo: String!, $limit: Int!) { x }
fragment pr on PullRequest{number,isDraft}`, map[string]any{"owner": "octo", "repo": "hello", "limit": 1})
	data, _ := json.Marshal(list["data"])
	if string(data) != `{"repository":{"pullRequests":{"nodes":[{"isDraft":true,"number":2}],"pageInfo":{"endCursor":"1","hasNextPage":true},"totalCount":2}}}` {
		t.Errorf("list = %s", data)
	}

	bad := graphQL(t, s, `query PullRequestByNumber($owner: String!, $repo: String!, $pr_number: Int!) { x }
fragment pr on PullRequest{number,secret}`, map[string]any{"owner": "octo", "repo": "hello", "pr_number": 1})
	if errs, _ := bad["errors"].([]any); len(errs) != 1 {
		t.Errorf("unknown field = %v", bad)
	}

	for q, want := range map[string][]int{
		"repo:octo/hello type:pr":                         {2, 1},
		"repo:octo/hello is:draft":                        {2},
		"repo:octo/hello author:@me":                      {1},
		"repo:octo/hello review-requested:@me":            {2},
		"repo:octo/hello label:bug":                       {1},
		"repo:octo/hello text":                            {1},
		"( text OR fix ) repo:octo/hello state:open":      {2, 1},
		`repo:octo/hello label:"bug"`:                     {1},
		"repo:octo/hello state:closed":                    nil,
		"repo:evil/x leak":                                {1},
		"repo:octo/hello is:open base:main head:fix":      {2},
		"repo:octo/hello is:pr draft:false assignee:none": nil,
	} {
		var got []int
		for _, rp := range s.searchPulls(q) {
			got = append(got, rp.pull.Number)
		}
		if !slices.Equal(got, want) {
			t.Errorf("search %q = %v, want %v", q, got, want)
		}
	}

	one.Diff = "diff --git a/x b/x\n"
	req := func(accept string) string {
		t.Helper()
		r, err := s.Client().Do(mustRequest(t, s.APIURL+"/repos/octo/hello/pulls/1", accept))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	if got := req("application/vnd.github.v3.diff"); got != one.Diff {
		t.Errorf("diff = %q", got)
	}
	if got := req("application/vnd.github+json"); !strings.Contains(got, `"head":{"label":"octo:feature"`) {
		t.Errorf("json = %s", got)
	}
}

func mustRequest(t *testing.T, url, accept string) *http.Request {
	t.Helper()
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+Token)
	req.Header.Set("Accept", accept)
	return req
}
