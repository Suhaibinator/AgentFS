package github

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/scm/githttp"
)

func testInstallationKey(t *testing.T) (*rsa.PrivateKey, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return key, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
}

func checkInstallationJWT(t *testing.T, key *rsa.PublicKey, authorization string, now time.Time) {
	t.Helper()
	token, ok := strings.CutPrefix(authorization, "Bearer ")
	parts := strings.Split(token, ".")
	if !ok || len(parts) != 3 {
		t.Error("invalid JWT authorization")
		return
	}
	var header struct {
		Algorithm string `json:"alg"`
	}
	var claims struct {
		Issuer string `json:"iss"`
		Issued int64  `json:"iat"`
		Expiry int64  `json:"exp"`
	}
	for i, dst := range []any{&header, &claims} {
		decoded, err := base64.RawURLEncoding.DecodeString(parts[i])
		if err != nil || json.Unmarshal(decoded, dst) != nil {
			t.Error("invalid JWT segment")
			return
		}
	}
	if header.Algorithm != "RS256" || claims.Issuer != "123" || claims.Issued != now.Add(-time.Minute).Unix() || claims.Expiry <= now.Unix() || claims.Expiry > now.Add(10*time.Minute).Unix() {
		t.Errorf("unexpected JWT header or claims: %+v %+v", header, claims)
	}
	digest := sha256.Sum256([]byte(strings.Join(parts[:2], ".")))
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature) != nil {
		t.Error("invalid GitHub App JWT signature")
	}
}

func TestInstallationAuthAndRefresh(t *testing.T) {
	key, privateKeyPEM := testInstallationKey(t)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	var offset atomic.Int64
	clock := func() time.Time { return now.Add(time.Duration(offset.Load())) }
	var exchanges, gitRequests atomic.Int64
	const server = "https://example.test"
	client := &http.Client{Transport: localTransport(func(req *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		if req.URL.Scheme != "https" || req.URL.Host != "example.test" {
			t.Errorf("unexpected request origin %s", req.URL)
		}
		switch req.URL.EscapedPath() {
		case "/proxy/api/v3/app/installations/456/access_tokens":
			if req.Method != http.MethodPost || req.Header.Get("Accept") != "application/vnd.github+json" || req.Header.Get("X-GitHub-Api-Version") == "" {
				t.Error("unexpected token exchange method or headers")
			}
			checkInstallationJWT(t, &key.PublicKey, req.Header.Get("Authorization"), clock())
			exchange := exchanges.Add(1)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"installation-token-%d","expires_at":%q}`, exchange, clock().Add(time.Hour).Format(time.RFC3339))
		case "/proxy/api/v3/repos/owner/repo/commits/heads%2Fmain":
			if req.Header.Get("Authorization") != fmt.Sprintf("Bearer installation-token-%d", exchanges.Load()) {
				t.Error("REST request did not use the current installation token")
			}
			fmt.Fprint(w, `{"sha":"pin"}`)
		case "/proxy/owner/repo.git/info/refs":
			gitRequests.Add(1)
			username, password, ok := req.BasicAuth()
			if !ok || username != "x-access-token" || password != "installation-token-1" {
				t.Error("Git discovery did not use installation Basic auth")
			}
			if req.URL.Query().Get("service") != "git-receive-pack" {
				t.Error("expected Git receive-pack discovery")
			}
			w.WriteHeader(http.StatusUnauthorized)
		default:
			t.Errorf("unexpected path %q", req.URL.EscapedPath())
			w.WriteHeader(http.StatusNotFound)
		}
		return w.Result(), nil
	})}
	app, err := NewInstallation(InstallationConfig{
		APIBaseURL: server + "/proxy/api/v3/", AppID: 123, InstallationID: 456, PrivateKeyPEM: privateKeyPEM, Client: client,
	})
	if err != nil {
		t.Fatal(err)
	}
	app.tokens.now = clock
	resolve := func() {
		t.Helper()
		if pin, err := app.Resolve(context.Background(), "owner/repo", "refs/heads/main"); err != nil || pin != "pin" {
			t.Errorf("resolve = %q, %v", pin, err)
		}
	}
	var readers sync.WaitGroup
	for range 8 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			resolve()
		}()
	}
	readers.Wait()
	if got := exchanges.Load(); got != 1 {
		t.Fatalf("exchanged tokens %d times during concurrent REST reads", got)
	}

	git := githttp.Config{AuthorName: "AgentFS", AuthorEmail: "example@example.test"}
	if err := app.WithInstallationGitHTTP("owner/repo", git); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Publish(context.Background(), "owner/repo", "main", strings.Repeat("a", 40), nil, "test"); err == nil {
		t.Fatal("expected server to reject Git discovery")
	}
	if exchanges.Load() != 1 || gitRequests.Load() != 1 {
		t.Fatal("expected Git discovery to reuse the cached REST token")
	}
	for _, clone := range []string{server + "/proxy/owner/other.git", server + "/untrusted/owner/repo.git", "https://other.test/proxy/owner/repo.git"} {
		git.CloneURL = clone
		if err := app.WithInstallationGitHTTP("owner/repo", git); err == nil {
			t.Errorf("configured publication outside the authorized repository path: %s", clone)
		}
	}
	offset.Store(int64(59 * time.Minute))
	resolve()
	if got := exchanges.Load(); got != 2 {
		t.Fatalf("expected a refresh one minute before expiration, got %d exchanges", got)
	}
}

func TestInstallationTokenExchangeRejectsRedirect(t *testing.T) {
	_, privateKeyPEM := testInstallationKey(t)
	var requests int
	client := &http.Client{Transport: localTransport(func(req *http.Request) (*http.Response, error) {
		requests++
		w := httptest.NewRecorder()
		if req.URL.Scheme != "https" || req.URL.Host != "api.github.com" || req.URL.Path != "/app/installations/456/access_tokens" {
			t.Errorf("unexpected request to %s", req.URL)
		}
		w.Header().Set("Location", "https://api.github.com/untrusted")
		w.WriteHeader(http.StatusTemporaryRedirect)
		return w.Result(), nil
	})}
	app, err := NewInstallation(InstallationConfig{
		AppID: 123, InstallationID: 456, PrivateKeyPEM: privateKeyPEM, Client: client,
	})
	if err != nil {
		t.Fatal(err)
	}
	if app.gitBase.String() != "https://github.com" {
		t.Fatalf("unexpected public clone base %s", app.gitBase)
	}
	_, err = app.Resolve(context.Background(), "owner/repo", "main")
	if err == nil || requests != 1 {
		t.Fatalf("expected a single rejected exchange, got %d requests and error %v", requests, err)
	}
}

func TestInstallationTransportRejectsOutOfScope(t *testing.T) {
	base, err := installationURL("https://example.test/prefix/api/v3")
	if err != nil {
		t.Fatal(err)
	}
	// No token cache or transport is necessary: all requests must return
	// before accessing credentials or crossing the transport boundary.
	transport := installationTransport{base: base}
	for _, address := range []string{
		"https://another.test/prefix/api/v3/repos",
		"http://example.test/prefix/api/v3/repos",
		"https://example.test:8443/prefix/api/v3/repos",
		"https://example.test/prefix/api/v30/repos",
		"https://example.test/prefix/api/v3%2Frepos",
		"https://example.test/prefix/api/v3/repos/%2e%2e/other",
	} {
		req := httptest.NewRequest(http.MethodGet, address, nil)
		if _, err := transport.RoundTrip(req); err == nil {
			t.Errorf("allowed out-of-scope request to %s", address)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "https://example.test/prefix/api/v3/repos", nil)
	req.Host = "other.test"
	if _, err := transport.RoundTrip(req); err == nil {
		t.Error("allowed a mismatched Host header")
	}
}
