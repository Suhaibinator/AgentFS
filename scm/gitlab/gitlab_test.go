package gitlab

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
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/githttp"
)

func TestRESTReads(t *testing.T) {
	const commit = "abc123"
	const project = "/platform/api/v4/projects/group%2Fproject"
	const repository = project + "/repository"
	file := []byte{0, 0xff, '\n'}
	client := testClient(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host != "gitlab.test" || r.Method != http.MethodGet || r.Header.Get("PRIVATE-TOKEN") != "test-token" {
			t.Errorf("unexpected method or credentials for %s", r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		query := r.URL.Query()
		switch r.URL.EscapedPath() {
		case project:
			fmt.Fprint(w, `{"default_branch":"feature/topic"}`)
		case repository + "/commits/feature%2Ftopic":
			fmt.Fprint(w, `{"id":"abc123"}`)
		case repository + "/tree":
			if query.Get("ref") != commit || query.Get("path") != "dir #1" {
				t.Errorf("unexpected tree query %v", query)
			}
			switch query.Get("page") {
			case "1":
				w.Header().Set("X-Next-Page", "2")
				fmt.Fprint(w, `[{"name":"tool","mode":"100755","id":"111111"},{"name":"z","mode":"040000","id":"222222"}]`)
			case "2":
				fmt.Fprint(w, `[{"name":"link","mode":"120000","id":"333333"},{"name":"module","mode":"160000","id":"444444"}]`)
			default:
				t.Errorf("unexpected tree page %v", query)
				w.WriteHeader(http.StatusBadRequest)
			}
		case repository + "/files/dir%20%231%2Fa%2Bb/raw":
			if query.Get("ref") != commit {
				t.Errorf("unexpected file query %v", query)
			}
			_, _ = w.Write(file)
		case repository + "/branches":
			switch query.Get("page") {
			case "1":
				w.Header().Set("Link", `<https://example.invalid/api/v4/projects/group%2Fproject/repository/branches?page=2>; rel="next"`)
				fmt.Fprint(w, `[{"name":"main"}]`)
			case "2":
				fmt.Fprint(w, `[{"name":"feature/topic"}]`)
			default:
				t.Errorf("unexpected branches page %v", query)
				w.WriteHeader(http.StatusBadRequest)
			}
		case repository + "/commits":
			if query.Get("ref_name") != commit || query.Get("first_parent") != "true" || query.Get("per_page") != "2" {
				t.Errorf("unexpected history query %v", query)
			}
			w.Header().Set("X-Next-Page", "2")
			fmt.Fprint(w, `[{"id":"abc123","message":"Merge\n","parent_ids":["parent1","parent2"]},{"id":"parent1","message":"Initial"}]`)
		default:
			t.Errorf("unexpected endpoint %s", r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	provider, err := New("https://gitlab.test/platform/api/v4/", "test-token", client)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if id, err := provider.Resolve(ctx, "group/project", "HEAD"); err != nil || id != commit {
		t.Fatalf("Resolve HEAD = %q, %v", id, err)
	}
	if id, err := provider.Resolve(ctx, "group/project", "feature/topic"); err != nil || id != commit {
		t.Fatalf("Resolve branch = %q, %v", id, err)
	}
	entries, err := provider.ReadDir(ctx, "group/project", commit, "dir #1")
	wantEntries := []scm.Entry{
		{Name: "link", Mode: fs.ModeSymlink | 0o777},
		{Name: "module", Mode: fs.ModeIrregular},
		{Name: "tool", Mode: 0o755},
		{Name: "z", Mode: fs.ModeDir | 0o755},
	}
	if err != nil || !reflect.DeepEqual(entries, wantEntries) {
		t.Fatalf("ReadDir = %#v, %v", entries, err)
	}
	tree, err := provider.ListTree(ctx, "group/project", commit, "dir #1")
	wantTree := []scm.TreeEntry{
		{Name: "link", Mode: fs.ModeSymlink | 0o777, OID: "333333"},
		{Name: "module", Mode: fs.ModeIrregular, OID: "444444"},
		{Name: "tool", Mode: 0o755, OID: "111111"},
		{Name: "z", Mode: fs.ModeDir | 0o755, OID: "222222"},
	}
	if err != nil || !reflect.DeepEqual(tree, wantTree) {
		t.Fatalf("ListTree = %#v, %v; want %#v", tree, err, wantTree)
	}
	if contents, err := provider.ReadFile(ctx, "group/project", commit, "dir #1/a+b"); err != nil || !bytes.Equal(contents, file) {
		t.Fatalf("ReadFile = %x, %v", contents, err)
	}
	if branches, err := provider.Branches(ctx, "group/project"); err != nil || !reflect.DeepEqual(branches, []string{"feature/topic", "main"}) {
		t.Fatalf("Branches = %#v, %v", branches, err)
	}
	history, err := provider.Log(ctx, "group/project", commit, 2)
	wantHistory := []scm.Commit{
		{ID: commit, Message: "Merge\n", Parents: []string{"parent1", "parent2"}},
		{ID: "parent1", Message: "Initial"},
	}
	if err != nil || !reflect.DeepEqual(history, wantHistory) {
		t.Fatalf("Log = %#v, %v", history, err)
	}
}

func TestMissingAndDenied(t *testing.T) {
	client := testClient(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v4/projects/5/repository/tree":
			if r.URL.Query().Get("path") == "" {
				fmt.Fprint(w, `[{"name":"empty","mode":"040000","id":"111111"}]`)
			} else {
				// Before GitLab 17.7, both empty and missing tree paths use 200.
				fmt.Fprint(w, `[]`)
			}
		case "/api/v4/projects/6/repository/branches":
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	provider, err := New("https://gitlab.test/api/v4", "", client)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := provider.ReadDir(ctx, "5", "commit", "missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing directory error = %v", err)
	}
	if contents, err := provider.ReadDir(ctx, "5", "commit", "empty"); err != nil || len(contents) != 0 {
		t.Errorf("empty directory contents = %#v, %v", contents, err)
	}
	if _, err := provider.ReadFile(ctx, "5", "commit", "missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing file error = %v", err)
	}
	if _, err := provider.ReadFile(ctx, "5", "commit", "../outside"); !errors.Is(err, fs.ErrInvalid) {
		t.Errorf("invalid path error = %v", err)
	}
	if _, err := provider.Branches(ctx, "6"); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("denied branches error = %v", err)
	}
}

func TestRESTPublishUnsupported(t *testing.T) {
	client := testClient(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request for unsupported publish: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	provider, err := New("https://gitlab.test/api/v4", "", client)
	if err != nil {
		t.Fatal(err)
	}
	id, err := provider.Publish(context.Background(), "5", "main", "parent", []scm.Change{{Path: "file"}}, "edit")
	if id != "" || !errors.Is(err, scm.ErrUnsupported) {
		t.Fatalf("Publish = %q, %v", id, err)
	}
}

func TestPublishUsesPinnedTreeAndExpectedBranchTip(t *testing.T) {
	const parent = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const stale = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	var posts, reads int
	var candidate string
	restClient := testClient(func(w http.ResponseWriter, r *http.Request) {
		reads++
		if r.URL.EscapedPath() != "/api/v4/projects/ns%2Fproject/repository/tree" ||
			r.URL.Query().Get("ref") != parent || r.Header.Get("PRIVATE-TOKEN") != "read-token" {
			t.Errorf("unexpected pinned tree request: %s", r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `[{"name":"keep","mode":"100755","id":"cccccccccccccccccccccccccccccccccccccccc"}]`)
	})
	pkt := func(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }
	gitClient := testClient(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host != "git.test" || r.Header.Get("PRIVATE-TOKEN") != "" {
			t.Errorf("unexpected Git HTTP request: %s", r.URL)
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/ns/project.git/info/refs":
			if r.URL.Query().Get("service") != "git-receive-pack" {
				t.Errorf("unexpected receive-pack query: %s", r.URL)
			}
			w.Header().Set("Content-Type", "application/x-git-receive-pack-advertisement")
			fmt.Fprint(w, pkt("# service=git-receive-pack\n"), "0000",
				pkt(parent+" refs/heads/main\x00report-status\n"), "0000")
		case r.Method == http.MethodPost && r.URL.Path == "/ns/project.git/git-receive-pack":
			posts++
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				return
			}
			command, _, ok := strings.Cut(string(body), "\x00")
			fields := strings.Fields(command)
			if !ok || len(fields) != 3 || len(fields[0]) != 44 ||
				fields[0][4:] != parent || fields[2] != "refs/heads/main" || len(fields[1]) != 40 {
				t.Errorf("unexpected atomic update command: %q", command)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			candidate = fields[1]
			w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
			fmt.Fprint(w, pkt("unpack ok\n"), pkt("ok refs/heads/main\n"), "0000")
		default:
			t.Errorf("unexpected Git endpoint: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	provider, err := New("https://gitlab.test/api/v4", "read-token", restClient)
	if err != nil {
		t.Fatal(err)
	}
	err = provider.WithGitHTTP("ns/project", githttp.Config{
		CloneURL: "https://git.test/ns/project.git", Client: gitClient,
		AuthorName: "Agent", AuthorEmail: "agent@example.test",
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	changes := []scm.Change{{Path: "new-file", Data: []byte("new content")}}
	if id, err := provider.Publish(ctx, "other/project", "main", parent, changes, "edit"); id != "" || !errors.Is(err, scm.ErrUnsupported) {
		t.Fatalf("unconfigured Publish = %q, %v", id, err)
	}
	if id, err := provider.Publish(ctx, "ns/project", "main", stale, changes, "edit"); id != "" || !errors.Is(err, scm.ErrConflict) {
		t.Fatalf("stale Publish = %q, %v", id, err)
	}
	if posts != 0 || reads != 0 {
		t.Fatalf("stale Publish performed %d posts and %d tree reads", posts, reads)
	}
	if id, err := provider.Publish(ctx, "ns/project", "main", parent, changes, "edit"); id == "" || id != candidate || err != nil {
		t.Fatalf("Publish = %q, %v, candidate %q", id, err, candidate)
	}
	if posts != 1 || reads != 1 {
		t.Fatalf("Publish performed %d posts and %d tree reads", posts, reads)
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func testClient(handler http.HandlerFunc) *http.Client {
	return &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, r)
		return recorder.Result(), nil
	})}
}
