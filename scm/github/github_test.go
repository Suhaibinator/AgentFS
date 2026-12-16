package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/githttp"
)

type localTransport func(*http.Request) (*http.Response, error)

func (f localTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func fakeProvider(t *testing.T, handler http.HandlerFunc) *Provider {
	t.Helper()
	client := &http.Client{Transport: localTransport(func(req *http.Request) (*http.Response, error) {
		if got := req.Header.Get("Authorization"); got != "Bearer token" {
			t.Errorf("Authorization = %q", got)
		}
		if got := req.Header.Get("Accept"); got != "application/vnd.github+json" {
			t.Errorf("Accept = %q", got)
		}
		if req.Method != http.MethodGet {
			t.Errorf("unexpected method %q", req.Method)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		return recorder.Result(), nil
	})}
	provider, err := New("https://example.test/api/v3", "token", client)
	if err != nil {
		t.Fatal(err)
	}
	return provider
}

func TestPinnedLazyRead(t *testing.T) {
	var requests []string
	provider := fakeProvider(t, func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.EscapedPath()
		requests = append(requests, path)
		switch path {
		case "/api/v3/repos/owner/repo/commits/heads%2Ffeature%2Fwork":
			w.Write([]byte(`{"sha":"pin"}`))
		case "/api/v3/repos/owner/repo/git/commits/pin":
			w.Write([]byte(`{"tree":{"sha":"root"}}`))
		case "/api/v3/repos/owner/repo/git/trees/root":
			w.Write([]byte(`{"tree":[{"path":"other","mode":"040000","type":"tree","sha":"unneeded"},{"path":"src","mode":"040000","type":"tree","sha":"source"}]}`))
		case "/api/v3/repos/owner/repo/git/trees/source":
			w.Write([]byte(`{"tree":[{"path":"script","mode":"100755","type":"blob","sha":"data"},{"path":"link","mode":"120000","type":"blob","sha":"unused"}]}`))
		case "/api/v3/repos/owner/repo/git/blobs/data":
			w.Write([]byte(`{"content":"AP8K","encoding":"base64"}`))
		default:
			t.Errorf("unexpected request %s", path)
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	pin, err := provider.Resolve(ctx, "owner/repo", "refs/heads/feature/work")
	if err != nil || pin != "pin" {
		t.Fatalf("Resolve = %q, %v", pin, err)
	}
	entries, err := provider.ReadDir(ctx, "owner/repo", pin, "src")
	want := []scm.Entry{{Name: "link", Mode: fs.ModeSymlink | 0o777}, {Name: "script", Mode: 0o755}}
	if err != nil || !reflect.DeepEqual(entries, want) {
		t.Fatalf("ReadDir = %v, %v", entries, err)
	}
	if len(requests) != 4 {
		t.Fatalf("ReadDir made extra requests: %v", requests)
	}
	tree, err := provider.ListTree(ctx, "owner/repo", pin, "")
	wantTree := []scm.TreeEntry{
		{Name: "other", Mode: fs.ModeDir | 0o755, OID: "unneeded"},
		{Name: "src", Mode: fs.ModeDir | 0o755, OID: "source"},
	}
	if err != nil || !reflect.DeepEqual(tree, wantTree) || len(requests) != 6 {
		t.Fatalf("ListTree = %v, %v, requests = %v", tree, err, requests)
	}
	tree, err = provider.ListTree(ctx, "owner/repo", pin, "src")
	wantTree = []scm.TreeEntry{
		{Name: "link", Mode: fs.ModeSymlink | 0o777, OID: "unused"},
		{Name: "script", Mode: 0o755, OID: "data"},
	}
	if err != nil || !reflect.DeepEqual(tree, wantTree) || len(requests) != 9 {
		t.Fatalf("ListTree src = %v, %v, requests = %v", tree, err, requests)
	}
	content, err := provider.ReadFile(ctx, "owner/repo", pin, "src/script")
	if err != nil || !reflect.DeepEqual(content, []byte{0, 255, 10}) {
		t.Fatalf("ReadFile = %v, %v", content, err)
	}
	if _, err := provider.ReadFile(ctx, "owner/repo", pin, "src/missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing file returned %v", err)
	}
}

func TestListsFollowPagination(t *testing.T) {
	provider := fakeProvider(t, func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		page := query.Get("page")
		switch r.URL.Path {
		case "/api/v3/repos/owner/repo/branches":
			switch page {
			case "1":
				w.Header().Set("Link", `<https://example.invalid/branches?page=2>; rel="next"`)
				w.Write([]byte(`[{"name":"main"}]`))
			case "2":
				w.Write([]byte(`[{"name":"dev"}]`))
			default:
				t.Errorf("unexpected page %s", page)
			}
		case "/api/v3/repos/owner/repo/commits":
			if query.Get("sha") != "pinned" || query.Get("per_page") != "2" {
				t.Errorf("unexpected commit query %s", query.Encode())
			}
			switch page {
			case "1":
				w.Header().Set("Link", `<https://example.invalid/commits?page=2>; rel="next"`)
				w.Write([]byte(`[{"sha":"pinned","commit":{"message":"change"},"parents":[{"sha":"initial"}]}]`))
			case "2":
				w.Write([]byte(`[{"sha":"initial","commit":{"message":"first"},"parents":[]}]`))
			default:
				t.Errorf("unexpected page %s", page)
			}
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	branches, err := provider.Branches(ctx, "owner/repo")
	if err != nil || !reflect.DeepEqual(branches, []string{"dev", "main"}) {
		t.Fatalf("Branches = %v, %v", branches, err)
	}
	commits, err := provider.Log(ctx, "owner/repo", "pinned", 2)
	want := []scm.Commit{
		{ID: "pinned", Message: "change", Parents: []string{"initial"}},
		{ID: "initial", Message: "first", Parents: []string{}},
	}
	if err != nil || !reflect.DeepEqual(commits, want) {
		t.Fatalf("Log = %v, %v", commits, err)
	}
}

func TestPublishRequiresExplicitGitHTTP(t *testing.T) {
	provider := fakeProvider(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected REST request %v", r.URL)
	})
	ctx := context.Background()
	if _, err := provider.Publish(ctx, "owner/repo", "main", "pin", nil, "change"); !errors.Is(err, scm.ErrUnsupported) {
		t.Fatalf("Publish = %v", err)
	}
}

func TestPublishUsesPinnedTreeAndExpectedTip(t *testing.T) {
	const expected = "1111111111111111111111111111111111111111"
	const root = "2222222222222222222222222222222222222222"
	const unchanged = "3333333333333333333333333333333333333333"
	provider := fakeProvider(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/repos/owner/repo/git/commits/" + expected:
			fmt.Fprintf(w, `{"tree":{"sha":%q}}`, root)
		case "/api/v3/repos/owner/repo/git/trees/" + root:
			fmt.Fprintf(w, `{"tree":[{"path":"keep","mode":"100755","type":"blob","sha":%q}]}`, unchanged)
		default:
			t.Errorf("unexpected REST request %v", r.URL)
			http.NotFound(w, r)
		}
	})
	packet := func(line string) string {
		return fmt.Sprintf("%04x%s", len(line)+4, line)
	}
	var refCommand []string
	var advertised = expected
	gitClient := &http.Client{Transport: localTransport(func(req *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		switch {
		case req.Method == http.MethodGet && req.URL.RequestURI() == "/owner/repo.git/info/refs?service=git-receive-pack":
			w.Header().Set("Content-Type", "application/x-git-receive-pack-advertisement")
			fmt.Fprint(w, packet("# service=git-receive-pack\n"), "0000", packet(advertised+" refs/heads/main\x00report-status\n"), "0000")
		case req.Method == http.MethodPost && req.URL.Path == "/owner/repo.git/git-receive-pack":
			body, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatal(err)
			}
			command, pack, ok := strings.Cut(string(body), "0000PACK")
			if !ok || len(command) < 4 || len(pack) == 0 {
				t.Fatalf("invalid receive-pack request %q", body)
			}
			refCommand = strings.Fields(strings.SplitN(command[4:], "\x00", 2)[0])
			w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
			fmt.Fprint(w, packet("unpack ok\n"), packet("ok refs/heads/main\n"), "0000")
		default:
			t.Errorf("unexpected Git request %v", req.URL)
			w.WriteHeader(http.StatusNotFound)
		}
		return w.Result(), nil
	})}
	if err := provider.WithGitHTTP("owner/repo", githttp.Config{
		CloneURL: "https://git.example.test/owner/repo.git", Client: gitClient,
		AuthorName: "AgentFS", AuthorEmail: "agentfs@example.test",
	}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	changes := []scm.Change{{Path: "new", Data: []byte("content")}}
	commit, err := provider.Publish(ctx, "owner/repo", "main", expected, changes, "change")
	if err != nil || len(commit) != 40 || !reflect.DeepEqual(refCommand, []string{expected, commit, "refs/heads/main"}) {
		t.Fatalf("Publish = %q, %v with command %v", commit, err, refCommand)
	}
	advertised = commit
	refCommand = nil
	if _, err := provider.Publish(ctx, "owner/repo", "main", expected, changes, "change"); !errors.Is(err, scm.ErrConflict) {
		t.Fatalf("stale Publish = %v", err)
	}
	if refCommand != nil {
		t.Fatalf("stale Publish sent command %v", refCommand)
	}
}
