package gitea

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/githttp"
)

type testTransport func(*http.Request) (*http.Response, error)

func (f testTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func testProvider(t *testing.T, handler http.HandlerFunc) *Provider {
	t.Helper()
	transport := testTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "gitea.example.com" || req.Method != "GET" || req.Header.Get("Authorization") != "token gitea-test" {
			t.Fatalf("unexpected request %s %s", req.Method, req.URL)
		}
		rec := httptest.NewRecorder()
		handler(rec, req)
		return rec.Result(), nil
	})
	provider, err := New("https://gitea.example.com/install/api/v1/", "gitea-test", &http.Client{Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	return provider
}

func TestPinnedTreeAndBlob(t *testing.T) {
	p := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		endpoint := strings.TrimPrefix(r.URL.Path, "/install/api/v1/repos/team/project")
		switch endpoint {
		case "/git/trees/old-commit":
			switch r.URL.Query().Get("page") {
			case "1":
				io.WriteString(w, `{"tree":[{"path":"run","mode":"100755","sha":"executable"}],"truncated":true}`)
			case "2":
				io.WriteString(w, `{"tree":[{"path":"sub #dir","mode":"040000","sha":"subtree"},{"path":"link","mode":"120000","sha":"link-target"}]}`)
			default:
				t.Fatalf("unexpected tree page: %s", r.URL)
			}
		case "/git/trees/subtree":
			io.WriteString(w, `{"tree":[{"path":"binary?.txt","mode":"100644","sha":"binary"}]}`)
		case "/git/blobs/binary":
			io.WriteString(w, `{"encoding":"base64","content":"AAH/"}`)
		case "/git/blobs/link-target":
			io.WriteString(w, `{"encoding":"base64","content":"cnVu"}`)
		default:
			t.Fatalf("unexpected request: %s", r.URL)
		}
	})
	ctx := context.Background()
	const repo, pin = "team/project", "old-commit"
	entries, err := p.ReadDir(ctx, repo, pin, "")
	want := []scm.Entry{{Name: "link", Mode: fs.ModeSymlink | 0777}, {Name: "run", Mode: 0755}, {Name: "sub #dir", Mode: fs.ModeDir | 0755}}
	if err != nil || !reflect.DeepEqual(entries, want) {
		t.Fatalf("root = %v, %v; want %v", entries, err, want)
	}
	tree, err := p.ListTree(ctx, repo, pin, "")
	wantTree := []scm.TreeEntry{
		{Name: "link", Mode: fs.ModeSymlink | 0o777, OID: "link-target"},
		{Name: "run", Mode: 0o755, OID: "executable"},
		{Name: "sub #dir", Mode: fs.ModeDir | 0o755, OID: "subtree"},
	}
	if err != nil || !reflect.DeepEqual(tree, wantTree) {
		t.Fatalf("ListTree = %v, %v; want %v", tree, err, wantTree)
	}
	entries, err = p.ReadDir(ctx, repo, pin, "sub #dir")
	if err != nil || !reflect.DeepEqual(entries, []scm.Entry{{Name: "binary?.txt", Mode: 0644}}) {
		t.Fatalf("subdirectory = %v, %v", entries, err)
	}
	data, err := p.ReadFile(ctx, repo, pin, "sub #dir/binary?.txt")
	if err != nil || !bytes.Equal(data, []byte{0, 1, 255}) {
		t.Fatalf("file = %v, %v", data, err)
	}
	data, err = p.ReadFile(ctx, repo, pin, "link")
	if err != nil || string(data) != "run" {
		t.Fatalf("symlink target = %q, %v", data, err)
	}
	_, err = p.ReadFile(ctx, repo, pin, "sub #dir/missing")
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing file = %v", err)
	}
}

func TestResolveBranchesAndHistory(t *testing.T) {
	p := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/install/api/v1/repos/team/project/branches":
			w.Header().Set("X-Total-Count", "2")
			switch q.Get("page") {
			case "1":
				io.WriteString(w, `[{"name":"topic/with+space"}]`)
			case "2":
				io.WriteString(w, `[{"name":"main"}]`)
			default:
				t.Fatalf("unexpected branch page %s", r.URL)
			}
		case "/install/api/v1/repos/team/project/commits":
			switch q.Get("sha") {
			case "", "refs/heads/topic/with+space":
				if q.Get("limit") != "1" {
					t.Fatalf("unexpected resolve query %s", r.URL)
				}
				io.WriteString(w, `[{"sha":"pinned-commit"}]`)
			case "pinned-commit":
				w.Header().Set("X-Total-Count", "3")
				switch q.Get("page") {
				case "1":
					io.WriteString(w, `[{"sha":"pinned-commit","commit":{"message":"merge"},"parents":[{"sha":"p1"},{"sha":"p2"}]}]`)
				case "2":
					io.WriteString(w, `[{"sha":"p1","commit":{"message":"previous"}}]`)
				default:
					t.Fatalf("history exceeded limit: %s", r.URL)
				}
			default:
				http.NotFound(w, r)
			}
		default:
			t.Fatalf("unexpected request %s", r.URL)
		}
	})
	ctx := context.Background()
	const repo = "team/project"
	for _, ref := range []string{"HEAD", "refs/heads/topic/with+space"} {
		id, err := p.Resolve(ctx, repo, ref)
		if err != nil || id != "pinned-commit" {
			t.Fatalf("resolve %s = %q, %v", ref, id, err)
		}
	}
	if _, err := p.Resolve(ctx, repo, "missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("resolve missing = %v", err)
	}
	branches, err := p.Branches(ctx, repo)
	if err != nil || !reflect.DeepEqual(branches, []string{"main", "topic/with+space"}) {
		t.Fatalf("branches = %v, %v", branches, err)
	}
	commits, err := p.Log(ctx, repo, "pinned-commit", 2)
	want := []scm.Commit{{ID: "pinned-commit", Message: "merge", Parents: []string{"p1", "p2"}}, {ID: "p1", Message: "previous"}}
	if err != nil || !reflect.DeepEqual(commits, want) {
		t.Fatalf("log = %v, %v; want %v", commits, err, want)
	}
}

func TestPublishRequiresScopedSmartHTTP(t *testing.T) {
	p := testProvider(t, func(_ http.ResponseWriter, r *http.Request) {
		t.Fatalf("unexpected request %s", r.URL)
	})
	_, err := p.Publish(context.Background(), "team/project", "main", "parent", []scm.Change{{Path: "file", Data: []byte("new data")}}, "update")
	if !errors.Is(err, scm.ErrUnsupported) {
		t.Fatalf("publish with no Smart HTTP configuration = %v", err)
	}
}

func TestPublishUsesPinnedGiteaTree(t *testing.T) {
	parent := strings.Repeat("1", 40)
	pinnedTreeRead := false
	p := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		if want := "/install/api/v1/repos/team/project/git/trees/" + parent; r.URL.Path != want {
			t.Fatalf("pinned tree request = %s; want %s", r.URL.Path, want)
		}
		pinnedTreeRead = true
		io.WriteString(w, `{"tree":[]}`)
	})
	packet := func(data string) string {
		return fmt.Sprintf("%04x%s", len(data)+4, data)
	}
	var pushed string
	cloneClient := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		switch {
		case r.Method == "GET" && r.URL.RequestURI() == "/team/project.git/info/refs?service=git-receive-pack":
			rec.Header().Set("Content-Type", "application/x-git-receive-pack-advertisement")
			io.WriteString(rec, packet("# service=git-receive-pack\n")+"0000"+packet(parent+" refs/heads/main\x00report-status\n")+"0000")
		case r.Method == "POST" && r.URL.Path == "/team/project.git/git-receive-pack":
			body, err := io.ReadAll(r.Body)
			if err != nil || len(body) < 4 {
				t.Fatalf("could not read push request: %v", err)
			}
			limit, err := strconv.ParseUint(string(body[:4]), 16, 16)
			if err != nil || limit < 4 || limit+8 > uint64(len(body)) {
				t.Fatalf("invalid Git command packet: %q", body[:4])
			}
			update, capabilities, _ := strings.Cut(string(body[4:limit]), "\x00")
			command := strings.Fields(update)
			if !pinnedTreeRead || len(command) != 3 || command[0] != parent || command[2] != "refs/heads/main" || strings.TrimSpace(capabilities) != "report-status" {
				t.Fatalf("unexpected pinned push command: %q", command)
			}
			if !bytes.HasPrefix(body[limit:], []byte("0000PACK")) {
				t.Fatal("push omitted its packfile")
			}
			pushed = command[1]
			rec.Header().Set("Content-Type", "application/x-git-receive-pack-result")
			io.WriteString(rec, packet("unpack ok\n")+packet("ok refs/heads/main\n")+"0000")
		default:
			t.Fatalf("unexpected Smart HTTP request %s %s", r.Method, r.URL)
		}
		return rec.Result(), nil
	})}
	err := p.WithGitHTTP("team/project", githttp.Config{
		CloneURL: "https://gitea.example.com/team/project.git", Client: cloneClient,
		AuthorName: "Test Author", AuthorEmail: "test@example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	commit, err := p.Publish(context.Background(), "team/project", "main", parent, []scm.Change{{Path: "new", Data: []byte("data")}}, "publish")
	if err != nil || commit == "" || commit != pushed {
		t.Fatalf("published %q with %v; pushed %q", commit, err, pushed)
	}
}
