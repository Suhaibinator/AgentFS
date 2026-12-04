package rest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

type testTransport func(*http.Request) (*http.Response, error)

func (f testTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestEncodedPathAndRawResponse(t *testing.T) {
	transport := testTransport(func(r *http.Request) (*http.Response, error) {
		if want := "/self%20hosted/api/projects/group%2Frepo/files/a%2Fb%3F%23?ref=feature%2Ftopic"; r.URL.RequestURI() != want {
			t.Errorf("request URI = %q, want %q", r.URL.RequestURI(), want)
		}
		if got := r.Header.Get("Private-Token"); got != "original" {
			t.Errorf("token = %q, want the configured token", got)
		}
		recorder := httptest.NewRecorder()
		recorder.Header().Set("X-Next-Page", "2")
		_, _ = recorder.Write([]byte{0, 255})
		return recorder.Result(), nil
	})

	defaults := http.Header{"Private-Token": {"original"}}
	client, err := New("https://example.test/self%20hosted/api/", &http.Client{Transport: transport}, defaults)
	if err != nil {
		t.Fatal(err)
	}
	defaults.Set("Private-Token", "changed")
	var out []byte
	headers, err := client.Do(context.Background(), http.MethodGet,
		Path("projects", "group/repo", "files", "a/b?#"), url.Values{"ref": {"feature/topic"}}, nil, &out)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "\x00\xff" || headers.Get("X-Next-Page") != "2" {
		t.Fatalf("response = %x, %v", out, headers)
	}
}

func TestRedirectAndStatusDoNotExposeCredentials(t *testing.T) {
	transport := testTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "example.test" {
			t.Fatal("redirect reached another server")
		}
		recorder := httptest.NewRecorder()
		recorder.Header().Set("Location", "https://other.example.test")
		recorder.WriteHeader(http.StatusTemporaryRedirect)
		_, _ = fmt.Fprintln(recorder, "credentials in error body")
		return recorder.Result(), nil
	})
	client, err := New("https://example.test", &http.Client{Transport: transport}, http.Header{"Private-Token": {"secret"}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Do(context.Background(), http.MethodGet, "/file", url.Values{"token": {"secret"}}, nil, nil)
	if Status(fmt.Errorf("adapter read: %w", err)) != http.StatusTemporaryRedirect {
		t.Fatalf("error = %v, want HTTP 307", err)
	}
	if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "credentials") {
		t.Fatal("error exposed sensitive data")
	}
}

func TestInvalidPathsAndContext(t *testing.T) {
	transport := testTransport(func(r *http.Request) (*http.Response, error) {
		return nil, r.Context().Err()
	})
	client, err := New("https://example.test/api", &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"//example.net", "/%2e%2e/key", "/a%2f..%2fb", "/a?key", "/%zz", "/a%5cb"} {
		if _, err := client.endpoint(path, nil); err == nil {
			t.Errorf("accepted invalid path %q", path)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = client.Do(ctx, http.MethodGet, "/file", nil, nil, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want cancellation", err)
	}
}
