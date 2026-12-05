package github_test

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/internal/fakegithub"
	"github.com/Suhaibinator/AgentFS/scm"
)

func TestAPIGetAgainstFake(t *testing.T) {
	server, provider := fakeForge(t)
	server.AddRepo("octo", "hello")
	ctx := context.Background()
	server.SetAPIFixture("/repos/octo/hello/items", fakegithub.APIFixture{
		Pages: []string{`[1]`, `[2]`},
		Header: http.Header{
			"X-Github-Request-Id": {"ID"}, "Set-Cookie": {"s=1"}, "X-Oauth-Scopes": {"repo"},
			"Github-Authentication-Token-Expiration": {"never"}, "Etag": {`"e"`},
		},
	})

	resp, err := provider.APIGet(ctx, scm.APIRequest{Path: "repos/octo/hello/items", Query: url.Values{"per_page": {"1"}}})
	if err != nil || resp.StatusCode != 200 || string(resp.Body) != "[1]" || resp.Proto != "HTTP/1.1" {
		t.Fatalf("APIGet = %+v, %v", resp, err)
	}
	if resp.NextPath != "repos/octo/hello/items" || resp.NextQuery.Encode() != "page=2&per_page=1" {
		t.Fatalf("next = %q %v", resp.NextPath, resp.NextQuery)
	}
	for _, name := range []string{"Set-Cookie", "X-Oauth-Scopes", "Github-Authentication-Token-Expiration"} {
		if resp.Header.Get(name) != "" {
			t.Fatalf("header %s leaked: %v", name, resp.Header)
		}
	}
	if resp.Header.Get("X-Github-Request-Id") != "ID" || resp.Header.Get("Etag") != `"e"` || resp.Header.Get("Content-Type") == "" {
		t.Fatalf("headers = %v", resp.Header)
	}
	resp, err = provider.APIGet(ctx, scm.APIRequest{Path: resp.NextPath, Query: resp.NextQuery})
	if err != nil || string(resp.Body) != "[2]" || resp.NextPath != "" {
		t.Fatalf("page 2 = %+v, %v", resp, err)
	}

	// Error statuses are responses, not errors, so gh api can print them.
	resp, err = provider.APIGet(ctx, scm.APIRequest{Path: "/repos/octo/hello/missing"})
	if err != nil || resp.StatusCode != 404 || !strings.Contains(string(resp.Body), "Not Found") {
		t.Fatalf("404 = %+v, %v", resp, err)
	}

	// The default media type, and an allowed override.
	server.SetAPIFixture("/repos/octo/hello/raw", fakegithub.APIFixture{Accept: "application/vnd.github.raw", ContentType: "text/plain", Body: "raw"})
	resp, err = provider.APIGet(ctx, scm.APIRequest{Path: "repos/octo/hello/raw", Accept: "application/vnd.github.raw"})
	if err != nil || string(resp.Body) != "raw" {
		t.Fatalf("raw = %+v, %v", resp, err)
	}
	reqs := server.Requests()
	if got := reqs[len(reqs)-1].Header.Get("Accept"); got != "application/vnd.github.raw" {
		t.Fatalf("Accept = %q", got)
	}
	if got := reqs[0].Header.Get("Accept"); got != "application/vnd.github+json" {
		t.Fatalf("default Accept = %q", got)
	}

	// Bounded bodies.
	server.SetAPIFixture("/repos/octo/hello/big", fakegithub.APIFixture{Body: strings.Repeat("x", 100)})
	if _, err := provider.APIGet(ctx, scm.APIRequest{Path: "repos/octo/hello/big", MaxBytes: 10}); err == nil || err.Error() != "the API response exceeds 10 bytes" {
		t.Fatalf("big = %v", err)
	}

	// Redirects are returned, never followed.
	server.SetAPIFixture("/repos/octo/hello/moved", fakegithub.APIFixture{Status: 302, Header: http.Header{"Location": {"https://evil.example/x"}}})
	resp, err = provider.APIGet(ctx, scm.APIRequest{Path: "repos/octo/hello/moved"})
	if err != nil || resp.StatusCode != 302 || resp.Header.Get("Location") != "" {
		t.Fatalf("redirect = %+v, %v", resp, err)
	}
}

func TestAPIGetRefusals(t *testing.T) {
	server, provider := fakeForge(t)
	server.AddRepo("octo", "hello")
	ctx := context.Background()
	for _, path := range []string{"", "/", "repos/octo/hello?x=1", "repos/octo/hello#f", `repos\octo`, "//evil.example/repos/octo/hello"} {
		if _, err := provider.APIGet(ctx, scm.APIRequest{Path: path}); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("path %q: %v", path, err)
		}
	}
	for _, accept := range []string{"text/html", "application/vnd.github+json\r\nX: y", "application/vnd.evil+json"} {
		if _, err := provider.APIGet(ctx, scm.APIRequest{Path: "repos/octo/hello", Accept: accept}); err == nil {
			t.Errorf("accept %q allowed", accept)
		}
	}
	if n := len(server.Requests()); n != 0 {
		t.Fatalf("refusals sent %d requests", n)
	}
	for _, link := range []string{
		"<https://evil.example/repos/octo/hello/x?page=2>; rel=\"next\"",
		"<http://api.github.com/repos/octo/hello/x?page=2>; rel=\"next\"",
		"<https://user@api.github.com/repos/octo/hello/x?page=2>; rel=\"next\"",
		"<https://api.github.com/x#f>; rel=\"next\"",
	} {
		server.SetAPIFixture("/repos/octo/hello/link", fakegithub.APIFixture{Body: "[]", Header: http.Header{"Link": {link}}})
		if _, err := provider.APIGet(ctx, scm.APIRequest{Path: "repos/octo/hello/link"}); err == nil || err.Error() != "GitHub returned a pagination link outside the API" {
			t.Errorf("link %s: %v", link, err)
		}
	}
}

func TestAPIMediaTypes(t *testing.T) {
	for _, ok := range []string{
		"application/vnd.github+json", "application/vnd.github.v3+json", "application/vnd.github.raw+json", "application/vnd.github.diff",
		"application/vnd.github.v3.patch", "application/vnd.github.sha", "application/json", "*/*", " Application/VND.github.RAW ",
		"application/vnd.github.html+json", "application/vnd.github.v3.star+json",
	} {
		if !scm.AllowedAPIMediaType(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "text/html", "application/vnd.github.v3+json, text/html", "application/vnd.github.squirrel-girl-preview+json", "application/xml"} {
		if scm.AllowedAPIMediaType(bad) {
			t.Errorf("%q allowed", bad)
		}
	}
}
