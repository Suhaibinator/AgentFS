package fakegithub

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func init() {
	HandleGraphQL("FakeServerProbe", func(s *Server, _ string, variables map[string]any) (any, error) {
		if variables["fail"] == true {
			return nil, GraphQLErrors{{Type: "NOT_FOUND", Message: "Could not resolve", Path: []any{"repository"}}}
		}
		return map[string]any{"viewer": map[string]any{"login": s.Viewer}}, nil
	})
	HandleGraphQL("FakeServerMutate", func(s *Server, _ string, _ map[string]any) (any, error) {
		return map[string]any{"ok": true}, nil
	})
}

func do(t *testing.T, s *Server, method, url, token, body string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := s.Client().Do(req)
	if err != nil {
		return nil, err.Error()
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp, string(data)
}

func TestServerRecordsAndAuthenticates(t *testing.T) {
	s := New(t)
	repo := s.AddRepo("octo", "hello")
	resp, body := do(t, s, "GET", s.APIURL+"/repos/octo/hello", "wrong", "")
	if resp.StatusCode != 401 || !strings.Contains(body, "Bad credentials") {
		t.Fatalf("bad token: %d %s", resp.StatusCode, body)
	}
	resp, body = do(t, s, "GET", s.APIURL+"/repos/octo/hello", Token, "")
	var info map[string]any
	if resp.StatusCode != 200 || json.Unmarshal([]byte(body), &info) != nil || info["full_name"] != "octo/hello" {
		t.Fatalf("repo: %d %s", resp.StatusCode, body)
	}
	resp, _ = do(t, s, "GET", s.APIURL+"/repos/octo/missing", Token, "")
	if resp.StatusCode != 404 {
		t.Fatalf("missing repo: %d", resp.StatusCode)
	}
	if n := s.Count("GET", "/repos/{owner}/{repo}"); n != 3 {
		t.Fatalf("Count = %d", n)
	}
	if len(s.Writes()) != 0 {
		t.Fatal("GETs recorded as writes")
	}

	for i := range 105 {
		s.Lock()
		s.AddComment(repo, 1, "monalisa", strings.Repeat("x", i+1))
		s.Unlock()
	}
	s.AddIssue(repo, "Bug", "")
	resp, body = do(t, s, "GET", s.APIURL+"/repos/octo/hello/issues/1/comments?per_page=100", Token, "")
	var page []map[string]any
	if resp.StatusCode != 200 || json.Unmarshal([]byte(body), &page) != nil || len(page) != 100 ||
		!strings.Contains(resp.Header.Get("Link"), "page=2") || !strings.Contains(resp.Header.Get("Link"), `rel="next"`) {
		t.Fatalf("pagination: %d %d %q", resp.StatusCode, len(page), resp.Header.Get("Link"))
	}

	s.ResetRequests()
	resp, _ = do(t, s, "POST", s.APIURL+"/repos/octo/hello/issues/1/comments", Token, `{"body":"hi"}`)
	if resp.StatusCode != 201 || len(s.Writes()) != 1 {
		t.Fatalf("POST: %v, writes %d", resp, len(s.Writes()))
	}
	s.DropResponse("POST", "/repos/octo/hello/issues/1/comments")
	if resp, msg := do(t, s, "POST", s.APIURL+"/repos/octo/hello/issues/1/comments", Token, `{"body":"dropped"}`); resp != nil || !strings.Contains(msg, "connection dropped") {
		t.Fatalf("drop: %v %s", resp, msg)
	}
	if got := repo.Comments[1][len(repo.Comments[1])-1].Body; got != "dropped" {
		t.Fatalf("dropped request was not applied: %q", got)
	}
	s.FailNext("GET", "/repos/octo/hello", 502, `{"message":"Bad gateway"}`)
	if resp, body := do(t, s, "GET", s.APIURL+"/repos/octo/hello", Token, ""); resp.StatusCode != 502 || !strings.Contains(body, "Bad gateway") {
		t.Fatalf("FailNext: %d %s", resp.StatusCode, body)
	}
	if resp, _ := do(t, s, "GET", s.APIURL+"/repos/octo/hello", Token, ""); resp.StatusCode != 200 {
		t.Fatal("FailNext applied twice")
	}
}

func TestServerGraphQL(t *testing.T) {
	s := New(t, WithEnterprise("ghe.example.com"))
	if s.APIURL != "https://ghe.example.com/api/v3" {
		t.Fatal(s.APIURL)
	}
	resp, body := do(t, s, "POST", "https://ghe.example.com/api/graphql", Token, `{"query":"query FakeServerProbe { viewer { login } }"}`)
	if resp.StatusCode != 200 || body != `{"data":{"viewer":{"login":"monalisa"}}}`+"\n" {
		t.Fatalf("query: %d %q", resp.StatusCode, body)
	}
	_, body = do(t, s, "POST", "https://ghe.example.com/api/graphql", Token, `{"query":"query FakeServerProbe { x }","variables":{"fail":true}}`)
	if !strings.Contains(body, `"type":"NOT_FOUND"`) || !strings.Contains(body, `"path":["repository"]`) {
		t.Fatalf("error: %s", body)
	}
	do(t, s, "POST", "https://ghe.example.com/api/graphql", Token, `{"query":"mutation FakeServerMutate { ok }"}`)
	if ops := s.Operations(); strings.Join(ops, ",") != "FakeServerProbe,FakeServerProbe,FakeServerMutate" {
		t.Fatalf("Operations = %q", ops)
	}
	if writes := s.Writes(); len(writes) != 1 || writes[0].Operation != "FakeServerMutate" {
		t.Fatalf("Writes = %+v", writes)
	}
	if r := s.Requests()[1]; r.Variables["fail"] != true || r.Path != "/api/graphql" {
		t.Fatalf("recorded %+v", r)
	}
	start := s.Now()
	s.Lock()
	s.Tick()
	s.Unlock()
	if !s.Now().Equal(start.Add(time.Second)) {
		t.Fatal("Tick did not advance the clock")
	}
}
