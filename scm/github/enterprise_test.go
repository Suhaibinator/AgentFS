package github

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/githttp"
)

func TestEnterpriseCustomTLSRoot(t *testing.T) {
	const host = "enterprise.internal.test"
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{host},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Minute),
		BasicConstraintsValid: true, IsCA: true,
		KeyUsage:    x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, public, private)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(certificate)
	serverTLS := &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: private}}}
	transport := &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: roots},
		DialContext: func(_ context.Context, _, address string) (net.Conn, error) {
			if address != host+":443" {
				t.Errorf("unexpected TLS address %s", address)
				return nil, errors.New("unrecognized host")
			}
			// An in-memory connection exercises certificate verification without an open socket.
			server, client := net.Pipe()
			go func() {
				defer server.Close()
				conn := tls.Server(server, serverTLS)
				req, err := http.ReadRequest(bufio.NewReader(conn))
				if err != nil {
					t.Errorf("enterprise TLS request: %v", err)
					return
				}
				defer req.Body.Close()
				if req.URL.Path != "/platform/api/v3/repos/team/project/commits" ||
					req.Header.Get("Authorization") != "Bearer enterprise-rest" {
					t.Error("unexpected HTTPS endpoint or credential")
				}
				const body = `[{"sha":"pin"}]`
				fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
			}()
			return client, nil
		},
	}
	defer transport.CloseIdleConnections()
	p, err := New("https://"+host+"/platform/api/v3", "enterprise-rest", &http.Client{Transport: transport, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if pin, err := p.Resolve(context.Background(), "team/project", "HEAD"); err != nil || pin != "pin" {
		t.Fatalf("Resolve over custom TLS = %q, %v", pin, err)
	}
}

func TestEnterpriseReadAndPublish(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is required for the receive-pack fixture")
	}
	const apiHost = "scm.internal.test"
	const gitHost = "git.internal.test"
	const apiRepo = "/platform/api/v3/repos/team/project"
	const clonePath = "/code/team/project.git"
	const ref = "refs/heads/main"

	repoRoot := t.TempDir()
	repo := filepath.Join(repoRoot, "team", "project.git")
	env := append(os.Environ(),
		"GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.test",
		"GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.test")
	git := func(input string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Env = env
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("", "init", "--bare", "--object-format=sha1", repo)
	git("", "-C", repo, "config", "http.receivepack", "true")
	blob := git("keep\n", "-C", repo, "hash-object", "-w", "--stdin")
	tree := git("100755 blob "+blob+"\tkeep.txt\n", "-C", repo, "mktree")
	parent := git("parent", "-C", repo, "commit-tree", tree)
	git("", "-C", repo, "update-ref", ref, parent)

	apiClient := &http.Client{Transport: localTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Scheme != "https" || req.URL.Host != apiHost || req.Method != http.MethodGet {
			t.Fatalf("unexpected REST request %s %s", req.Method, req.URL)
		}
		if req.Header.Get("Authorization") != "Bearer enterprise-rest" {
			t.Fatal("REST request used the wrong credentials")
		}
		w := httptest.NewRecorder()
		switch req.URL.EscapedPath() {
		case apiRepo + "/commits":
			if req.URL.Query().Has("sha") {
				if req.URL.Query().Get("sha") != parent {
					t.Fatal("log request lost the pinned commit")
				}
				fmt.Fprintf(w, `[{"sha":%q,"commit":{"message":"parent"},"parents":[]}]`, parent)
			} else {
				fmt.Fprintf(w, `[{"sha":%q}]`, parent)
			}
		case apiRepo + "/git/commits/" + parent:
			fmt.Fprintf(w, `{"tree":{"sha":%q}}`, tree)
		case apiRepo + "/git/trees/" + tree:
			fmt.Fprintf(w, `{"tree":[{"path":"keep.txt","mode":"100755","type":"blob","sha":%q}]}`, blob)
		case apiRepo + "/git/blobs/" + blob:
			fmt.Fprint(w, `{"content":"a2VlcAo=","encoding":"base64"}`)
		case apiRepo + "/branches":
			if req.URL.Query().Get("page") == "1" {
				w.Header().Set("Link", `<https://api.github.com/repos/team/project/branches?page=2>; rel="next"`)
				fmt.Fprint(w, `[{"name":"main"}]`)
			} else {
				fmt.Fprint(w, `[{"name":"feature"}]`)
			}
		case apiRepo + "/commits/redirect":
			w.Header().Set("Location", "https://api.github.com"+apiRepo+"/commits")
			w.WriteHeader(http.StatusFound)
		default:
			t.Fatalf("unexpected enterprise API path %s", req.URL)
		}
		return w.Result(), nil
	})}
	p, err := New("https://"+apiHost+"/platform/api/v3/", "enterprise-rest", apiClient)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const repoID = "team/project"
	pin, err := p.Resolve(ctx, repoID, "HEAD")
	if err != nil || pin != parent {
		t.Fatalf("Resolve = %s, %v", pin, err)
	}
	if data, err := p.ReadFile(ctx, repoID, pin, "keep.txt"); err != nil || string(data) != "keep\n" {
		t.Fatalf("ReadFile = %q, %v", data, err)
	}
	if entries, err := p.ReadDir(ctx, repoID, pin, ""); err != nil || !reflect.DeepEqual(entries, []scm.Entry{{Name: "keep.txt", Mode: 0o755}}) {
		t.Fatalf("ReadDir = %v, %v", entries, err)
	}
	if branches, err := p.Branches(ctx, repoID); err != nil || !reflect.DeepEqual(branches, []string{"feature", "main"}) {
		t.Fatalf("Branches = %v, %v", branches, err)
	}
	if commits, err := p.Log(ctx, repoID, pin, 1); err != nil || len(commits) != 1 || commits[0].ID != pin || commits[0].Message != "parent" {
		t.Fatalf("Log = %v, %v", commits, err)
	}
	if _, err := p.Resolve(ctx, repoID, "redirect"); err == nil {
		t.Fatal("REST redirect did not surface as an error")
	}

	var redirectGit bool
	gitClient := &http.Client{Transport: localTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Scheme != "https" || req.URL.Host != gitHost {
			t.Fatalf("unexpected Git request %s %s", req.Method, req.URL)
		}
		user, password, ok := req.BasicAuth()
		if !ok || user != "x-access-token" || password != "enterprise-git" {
			t.Fatal("Git request used the wrong credentials")
		}
		valid := req.Method == http.MethodGet && req.URL.RequestURI() == clonePath+"/info/refs?service=git-receive-pack" ||
			req.Method == http.MethodPost && req.URL.Path == clonePath+"/git-receive-pack"
		if !valid {
			t.Fatalf("unexpected Git endpoint %s %s", req.Method, req.URL)
		}
		if redirectGit {
			w := httptest.NewRecorder()
			w.Header().Set("Location", "https://github.com"+req.URL.RequestURI())
			w.WriteHeader(http.StatusTemporaryRedirect)
			return w.Result(), nil
		}
		cmd := exec.CommandContext(req.Context(), "git", "http-backend")
		cmd.Env = append(env,
			"GIT_PROJECT_ROOT="+repoRoot, "GIT_HTTP_EXPORT_ALL=1",
			"PATH_INFO="+strings.TrimPrefix(req.URL.Path, "/code"),
			"QUERY_STRING="+req.URL.RawQuery, "REQUEST_METHOD="+req.Method,
			"CONTENT_TYPE="+req.Header.Get("Content-Type"),
			fmt.Sprintf("CONTENT_LENGTH=%d", req.ContentLength))
		cmd.Stdin = req.Body
		if req.Body != nil {
			defer req.Body.Close()
		}
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git http-backend: %v", err)
		}
		status := "200 OK"
		if first, rest, ok := bytes.Cut(out, []byte("\r\n")); ok && bytes.HasPrefix(first, []byte("Status: ")) {
			status = string(bytes.TrimPrefix(first, []byte("Status: ")))
			out = rest
		}
		return http.ReadResponse(bufio.NewReader(io.MultiReader(strings.NewReader("HTTP/1.0 "+status+"\r\n"), bytes.NewReader(out))), req)
	})}
	transport := gitClient.Transport
	gitClient.Transport = localTransport(func(req *http.Request) (*http.Response, error) {
		req = req.Clone(req.Context())
		req.SetBasicAuth("x-access-token", "enterprise-git")
		return transport.RoundTrip(req)
	})
	if err := p.WithGitHTTP(repoID, githttp.Config{
		CloneURL: "https://" + gitHost + clonePath, Client: gitClient,
		AuthorName: "Fixture", AuthorEmail: "fixture@example.test",
	}); err != nil {
		t.Fatal(err)
	}
	changes := []scm.Change{{Path: "new.txt", Data: []byte("new\n")}}
	redirectGit = true
	if _, err := p.Publish(ctx, repoID, "main", parent, changes, "redirect"); err == nil {
		t.Fatal("Git redirect did not surface as an error")
	}
	redirectGit = false
	id, err := p.Publish(ctx, repoID, "main", parent, changes, "update")
	if err != nil || id != git("", "-C", repo, "rev-parse", ref) {
		t.Fatalf("Publish = %s, %v", id, err)
	}
	if got := git("", "-C", repo, "show", ref+":new.txt"); got != "new" {
		t.Fatalf("pushed contents = %q", got)
	}
	if got := git("", "-C", repo, "ls-tree", ref, "keep.txt"); !strings.HasPrefix(got, "100755 blob "+blob+"\t") {
		t.Fatalf("untouched executable = %q", got)
	}
	if _, err := p.Publish(ctx, repoID, "main", parent, changes, "stale"); !errors.Is(err, scm.ErrConflict) {
		t.Fatalf("stale Publish = %v", err)
	}
}
