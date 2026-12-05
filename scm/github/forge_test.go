package github_test

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/internal/fakegithub"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/github"
)

func fakeForge(t *testing.T, options ...fakegithub.Option) (*fakegithub.Server, *github.Provider) {
	t.Helper()
	server := fakegithub.New(t, options...)
	provider, err := github.New(server.APIURL, fakegithub.Token, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	return server, provider
}

func TestForgeCoreAgainstFake(t *testing.T) {
	server, provider := fakeForge(t)
	repo := server.AddRepo("octo", "hello")
	repo.Description = "demo"
	ctx := context.Background()

	if host := provider.ForgeHost(); host != "github.com" {
		t.Fatalf("ForgeHost = %q", host)
	}
	viewer, err := provider.Viewer(ctx)
	if err != nil || viewer.Login != "monalisa" || viewer.Name != "Mona Lisa Octocat" || viewer.IsBot {
		t.Fatalf("Viewer = %+v, %v", viewer, err)
	}
	if _, err := provider.Viewer(ctx); err != nil {
		t.Fatal(err)
	}
	if n := server.Count("GET", "/user"); n != 1 {
		t.Fatalf("viewer lookups = %d, want 1 (cached)", n)
	}
	status, err := provider.AuthStatus(ctx)
	if err != nil || status.Login != "monalisa" || status.Host != "github.com" || status.Method != "token" {
		t.Fatalf("AuthStatus = %+v, %v", status, err)
	}
	info, err := provider.Repository(ctx, "octo/hello", nil)
	if err != nil {
		t.Fatal(err)
	}
	if info.NameWithOwner != "octo/hello" || info.DefaultBranchRef.Name != "main" || info.URL != "https://github.com/octo/hello" ||
		info.Visibility != "PUBLIC" || info.ViewerPermission != "ADMIN" || info.Description != "demo" ||
		strings.Join(info.MergeMethods, ",") != "merge,rebase,squash" {
		t.Fatalf("Repository = %+v", info)
	}
	if _, err := provider.Repository(ctx, "octo/missing", nil); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing repository error = %v", err)
	}
	for _, r := range server.Requests() {
		if r.Header.Get("Authorization") != "Bearer "+fakegithub.Token {
			t.Errorf("request %s %s carried unexpected credentials", r.Method, r.Path)
		}
	}
}

func TestForgeCommentsAgainstFake(t *testing.T) {
	server, provider := fakeForge(t)
	repo := server.AddRepo("octo", "hello")
	issue := server.AddIssue(repo, "Bug", "")
	for i := range 105 {
		server.AddComment(repo, issue.Number, "hubot", strings.Repeat("x", i%3+1))
	}
	ctx := context.Background()
	comments, err := provider.ListComments(ctx, "octo/hello", issue.Number, scm.CommentListOptions{})
	if err != nil || len(comments) != 105 {
		t.Fatalf("ListComments = %d, %v", len(comments), err)
	}
	if server.Count("GET", "/repos/{owner}/{repo}/issues/{number}/comments") != 2 {
		t.Fatalf("expected two pages")
	}
	cutoff := server.Now()
	created, err := provider.CreateComment(ctx, "octo/hello", issue.Number, "hello")
	if err != nil {
		t.Fatal(err)
	}
	if created.Author.Login != "monalisa" || created.Body != "hello" || !strings.HasPrefix(created.URL, "https://github.com/octo/hello/issues/1#issuecomment-") {
		t.Fatalf("CreateComment = %+v", created)
	}
	recent, err := provider.ListComments(ctx, "octo/hello", issue.Number, scm.CommentListOptions{Since: cutoff.Add(time.Second)})
	if err != nil || len(recent) != 1 || recent[0].Body != "hello" {
		t.Fatalf("ListComments since = %+v, %v", recent, err)
	}
	if _, err := provider.CreateComment(ctx, "octo/hello", 99, "x"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("comment on missing issue = %v", err)
	}
	// A dropped response leaves the comment created on the server.
	server.DropResponse("POST", "/repos/octo/hello/issues/1/comments")
	if _, err := provider.CreateComment(ctx, "octo/hello", issue.Number, "lost"); err == nil {
		t.Fatal("dropped response succeeded")
	}
	if got := repo.Comments[issue.Number]; got[len(got)-1].Body != "lost" {
		t.Fatal("dropped write was not applied")
	}
}

func TestForgeEnterpriseGraphQLEndpoint(t *testing.T) {
	var paths []string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Write([]byte(`{"data":null,"errors":[{"type":"NOT_FOUND","message":"Could not resolve","path":["repository","pullRequest"]}]}`))
	}))
	defer backend.Close()
	provider, err := github.New(backend.URL+"/api/v3", "token", backend.Client())
	if err != nil {
		t.Fatal(err)
	}
	if err := github.GraphQLForTest(provider, context.Background()); err == nil ||
		err.Error() != "GraphQL: Could not resolve (repository.pullRequest)" || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("GraphQL error = %v", err)
	}
	if len(paths) != 1 || paths[0] != "/api/graphql" {
		t.Fatalf("GraphQL paths = %v", paths)
	}
}

func TestForgeWebHost(t *testing.T) {
	for base, want := range map[string]string{
		"":                                "github.com",
		"https://git.acme.example/api/v3": "git.acme.example",
		"https://api.acme.ghe.com":        "acme.ghe.com",
	} {
		provider, err := github.New(base, "", nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := provider.ForgeHost(); got != want {
			t.Errorf("ForgeHost(%q) = %q, want %q", base, got, want)
		}
	}
}

// Like GitHub CLI's HTTP client, the forge sanitizes every JSON response it
// decodes, REST and GraphQL: control characters arrive in caret notation.
// Raw bodies such as diffs are left to the caller.
func TestForgeSanitizesJSONResponses(t *testing.T) {
	server, provider := fakeForge(t)
	repo := server.AddRepo("octo", "hello")
	ctx := context.Background()
	server.AddIssue(repo, "Bug", "")
	server.AddComment(repo, 1, "hubot", "C\x1b[2J \u009b end\a")
	comments, err := provider.ListComments(ctx, "octo/hello", 1, scm.CommentListOptions{})
	if err != nil || len(comments) != 1 || comments[0].Body != "C^[[2J ^[ end^G" {
		t.Fatalf("REST comments = %+v, %v", comments, err)
	}
	repo.Description = "D\x1b]0;x\x07"
	info, err := provider.Repository(ctx, "octo/hello", []string{"description"})
	if err != nil || info.Description != "D^[]0;x^G" {
		t.Fatalf("GraphQL description = %+v, %v", info, err)
	}
	server.FailNext("GET", "/repos/octo/hello/issues/1/comments", 422, `{"message":"bad \u001b[31m value"}`)
	_, err = provider.ListComments(ctx, "octo/hello", 1, scm.CommentListOptions{})
	if err == nil || strings.ContainsRune(err.Error(), 0x1b) || !strings.Contains(err.Error(), "bad ^[[31m value") {
		t.Fatalf("error = %v", err)
	}
}
