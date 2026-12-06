package github

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/Suhaibinator/AgentFS/internal/ratelimit"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/githttp"
	"github.com/Suhaibinator/AgentFS/scm/internal/rest"
)

// InstallationConfig configures one GitHub App installation. APIBaseURL
// defaults to https://api.github.com. GitBaseURL defaults to https://github.com
// for the public API, or to the API URL without its /api/v3 suffix for GitHub
// Enterprise Server. Both URLs must use HTTPS. Client supplies transport, TLS
// configuration and timeouts for token exchange, REST and Smart HTTP.
type InstallationConfig struct {
	APIBaseURL     string
	GitBaseURL     string
	AppID          int64
	InstallationID int64
	PrivateKeyPEM  []byte
	Client         *http.Client
}

// Installation provides GitHub REST reads and optional Smart HTTP writes using
// a shared, short-lived installation access token.
type Installation struct {
	*Provider
	gitBase *url.URL
	client  http.Client
	tokens  *installationTokens
}

var (
	_ scm.Provider  = (*Installation)(nil)
	_ scm.TagLister = (*Installation)(nil)
)

// NewInstallation constructs a provider. The first authenticated request
// exchanges an App JWT for an installation token; tokens are kept in memory.
func NewInstallation(config InstallationConfig) (*Installation, error) {
	if config.AppID <= 0 || config.InstallationID <= 0 {
		return nil, errors.New("GitHub App and installation IDs must be positive")
	}
	key, err := parseInstallationKey(config.PrivateKeyPEM)
	if err != nil {
		return nil, err
	}
	apiBase := config.APIBaseURL
	if apiBase == "" {
		apiBase = "https://api.github.com"
	}
	apiURL, err := installationURL(apiBase)
	if err != nil {
		return nil, fmt.Errorf("GitHub App API base URL: %w", err)
	}
	gitBase := config.GitBaseURL
	if gitBase == "" {
		switch {
		case strings.EqualFold(apiURL.Host, "api.github.com") && strings.TrimSuffix(apiURL.Path, "/") == "":
			gitBase = "https://github.com"
		case strings.HasSuffix(strings.TrimSuffix(apiURL.Path, "/"), "/api/v3"):
			gitBase = "https://" + apiURL.Host + strings.TrimSuffix(strings.TrimSuffix(apiURL.EscapedPath(), "/"), "/api/v3")
		}
	}
	var gitURL *url.URL
	if gitBase != "" {
		gitURL, err = installationURL(gitBase)
		if err != nil {
			return nil, fmt.Errorf("GitHub App Git base URL: %w", err)
		}
	}
	client := config.Client
	if client == nil {
		client = http.DefaultClient
	}
	// Rate limits belong to the installation, whose token changes hourly,
	// and token exchanges to the App. Git hosts are limited per host.
	installationID := strconv.FormatInt(config.InstallationID, 10)
	apiTransport := ratelimit.Wrap(client, ratelimit.Options{Policy: ratelimit.GitHub, Identity: "installation:" + installationID})
	appClient := ratelimit.Wrap(client, ratelimit.Options{Policy: ratelimit.GitHub, Identity: "app:" + strconv.FormatInt(config.AppID, 10)})
	gitClient := ratelimit.Wrap(client, ratelimit.Options{Policy: ratelimit.Generic})
	tokens := &installationTokens{
		key: key, issuer: strconv.FormatInt(config.AppID, 10),
		endpoint: rest.Path("app", "installations", installationID, "access_tokens"),
		apiBase:  apiBase, client: *appClient, gate: make(chan struct{}, 1), now: time.Now,
	}
	// GraphQL is served beside the REST root (/api/graphql on Enterprise
	// Server), so the API transport also admits that one endpoint.
	graphqlURL, err := installationURL(graphQLRoot(apiBase) + "/graphql")
	if err != nil {
		return nil, fmt.Errorf("GitHub App GraphQL URL: %w", err)
	}
	apiClient := installationClient(apiTransport, apiURL, tokens, false)
	transport := apiClient.Transport.(installationTransport)
	transport.extra = graphqlURL
	apiClient.Transport = transport
	provider, err := New(apiBase, "", apiClient)
	if err != nil {
		return nil, err
	}
	installation := &Installation{Provider: provider, gitBase: gitURL, client: *gitClient, tokens: tokens}
	provider.forge.method = "GitHub App installation"
	provider.forge.viewer = installation.appViewer
	return installation, nil
}

// appViewer identifies the installation's bot account, which installation
// tokens cannot read from /user. The App's slug comes from GET /app, which
// authenticates with the App JWT.
func (i *Installation) appViewer(ctx context.Context) (scm.Actor, error) {
	jwt, err := i.tokens.jwt()
	if err != nil {
		return scm.Actor{}, err
	}
	headers := http.Header{}
	headers.Set("Accept", "application/vnd.github+json")
	headers.Set("X-GitHub-Api-Version", scm.APIVersion)
	headers.Set("Authorization", "Bearer "+jwt)
	client, err := rest.New(i.tokens.apiBase, &i.tokens.client, headers)
	if err != nil {
		return scm.Actor{}, err
	}
	var app struct {
		Slug string `json:"slug"`
	}
	if _, err := client.Do(ctx, http.MethodGet, "/app", nil, nil, &app); err != nil {
		return scm.Actor{}, fmt.Errorf("GitHub App lookup: %w", err)
	}
	if !validSegment(app.Slug) {
		return scm.Actor{}, errors.New("GitHub App returned an invalid slug")
	}
	return scm.Actor{Login: app.Slug + "[bot]", IsBot: true, Type: "Bot"}, nil
}

// WithInstallationGitHTTP configures publication using the installation token.
// CloneURL defaults to the Git base URL plus owner/repo.git. When provided,
// the clone URL must match that repository at the configured Git base URL;
// the .git suffix is optional. Client must be nil because the client from
// InstallationConfig supplies the authenticated transport.
func (i *Installation) WithInstallationGitHTTP(repo string, config githttp.Config) error {
	if _, err := repoPath(repo); err != nil {
		return err
	}
	if i.gitBase == nil {
		return errors.New("GitHub App publication requires a Git base URL")
	}
	if config.Client != nil {
		return errors.New("GitHub App publication uses the installation HTTP client")
	}
	repoURL := *i.gitBase
	repoURL.Path = strings.TrimSuffix(repoURL.Path, "/") + "/" + repo
	repoURL.RawPath = ""
	if config.CloneURL == "" {
		config.CloneURL = repoURL.String() + ".git"
	}
	clone, err := installationURL(config.CloneURL)
	if err != nil {
		return fmt.Errorf("GitHub App clone URL: %w", err)
	}
	clonePath := strings.TrimSuffix(clone.Path, "/")
	if !strings.EqualFold(clone.Host, repoURL.Host) || (clonePath != repoURL.Path && clonePath != repoURL.Path+".git") {
		return errors.New("GitHub App clone URL must match the repository at the Git base URL")
	}
	config.Client = installationClient(&i.client, clone, i.tokens, true)
	return i.Provider.WithGitHTTP(repo, config)
}

func installationURL(value string) (*url.URL, error) {
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.Opaque != "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || strings.Contains(value, "#") || !safeInstallationPath(u.Path) ||
		u.EscapedPath() != (&url.URL{Path: u.Path}).EscapedPath() {
		return nil, errors.New("expected an HTTPS URL with a canonical path and no credentials, query, or fragment")
	}
	return u, nil
}

func safeInstallationPath(p string) bool {
	if p == "" || p == "/" {
		return true
	}
	p = strings.TrimSuffix(p, "/")
	return strings.HasPrefix(p, "/") && path.Clean(p) == p && !strings.ContainsAny(p, "\\\x00")
}

func parseInstallationKey(value []byte) (*rsa.PrivateKey, error) {
	block, rest := pem.Decode(value)
	invalidKey := errors.New("GitHub App private key must be an unencrypted RSA PEM key")
	if block == nil || len(strings.TrimSpace(string(rest))) != 0 {
		return nil, invalidKey
	}
	var key *rsa.PrivateKey
	var err error
	switch block.Type {
	case "RSA PRIVATE KEY":
		key, err = x509.ParsePKCS1PrivateKey(block.Bytes)
	case "PRIVATE KEY":
		var parsed any
		parsed, err = x509.ParsePKCS8PrivateKey(block.Bytes)
		key, _ = parsed.(*rsa.PrivateKey)
	}
	if err != nil || key == nil || key.Validate() != nil {
		return nil, invalidKey
	}
	return key, nil
}

type installationTokens struct {
	key      *rsa.PrivateKey
	issuer   string
	endpoint string
	apiBase  string
	client   http.Client
	now      func() time.Time

	gate      chan struct{}
	token     string
	refreshAt time.Time
}

func (t *installationTokens) accessToken(ctx context.Context) (string, error) {
	select {
	case t.gate <- struct{}{}:
		defer func() { <-t.gate }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	if t.token != "" && t.now().Before(t.refreshAt) {
		return t.token, nil
	}
	t.token = ""
	jwt, err := t.jwt()
	if err != nil {
		return "", err
	}
	var result struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	headers := http.Header{}
	headers.Set("Accept", "application/vnd.github+json")
	headers.Set("X-GitHub-Api-Version", scm.APIVersion)
	headers.Set("Authorization", "Bearer "+jwt)
	exchange, err := rest.New(t.apiBase, &t.client, headers)
	if err != nil {
		return "", err
	}
	if _, err := exchange.Do(ctx, http.MethodPost, t.endpoint, nil, nil, &result); err != nil {
		return "", fmt.Errorf("GitHub App installation token exchange: %w", err)
	}
	now := t.now()
	if result.Token == "" || strings.IndexFunc(result.Token, func(r rune) bool { return r <= ' ' || r >= 127 }) != -1 || !result.ExpiresAt.After(now) {
		return "", errors.New("GitHub App returned an invalid installation token or expiration")
	}
	t.token = result.Token
	// Refresh one minute early, or halfway through a shorter token lifetime.
	t.refreshAt = result.ExpiresAt.Add(-min(time.Minute, result.ExpiresAt.Sub(now)/2))
	return t.token, nil
}

func (t *installationTokens) jwt() (string, error) {
	now := t.now()
	claims, err := json.Marshal(struct {
		Issuer    string `json:"iss"`
		IssuedAt  int64  `json:"iat"`
		ExpiresAt int64  `json:"exp"`
	}{t.issuer, now.Add(-time.Minute).Unix(), now.Add(9 * time.Minute).Unix()})
	if err != nil {
		return "", errors.New("could not encode GitHub App JWT claims")
	}
	encode := base64.RawURLEncoding.EncodeToString
	unsigned := encode([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + encode(claims)
	digest := sha256.Sum256([]byte(unsigned))
	signature, err := rsa.SignPKCS1v15(nil, t.key, crypto.SHA256, digest[:])
	if err != nil {
		return "", errors.New("could not sign GitHub App JWT")
	}
	return unsigned + "." + encode(signature), nil
}

type installationTransport struct {
	base   *url.URL
	next   http.RoundTripper
	tokens *installationTokens
	git    bool
	// extra is one additional exact endpoint outside base, such as the
	// Enterprise Server GraphQL endpoint beside the REST root.
	extra *url.URL
}

func installationClient(client *http.Client, base *url.URL, tokens *installationTokens, git bool) *http.Client {
	configured := *client
	next := configured.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	configured.Transport = installationTransport{base: base, next: next, tokens: tokens, git: git}
	configured.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &configured
}

// RateLimited implements ratelimit.Wrapped: installationClient's callers
// pass a rate-limited client, so the limiter sees the installation's
// requests after they gain their credentials.
func (installationTransport) RateLimited() {}

func (t installationTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	forwarded := false
	defer func() {
		if !forwarded && req.Body != nil {
			req.Body.Close()
		}
	}()
	prefix := strings.TrimSuffix(t.base.Path, "/")
	escapedPrefix := strings.TrimSuffix(t.base.EscapedPath(), "/")
	extra := !t.git && t.extra != nil && req.URL.Scheme == t.extra.Scheme && strings.EqualFold(req.URL.Host, t.extra.Host) &&
		(req.Host == "" || strings.EqualFold(req.Host, t.extra.Host)) && req.URL.User == nil && req.URL.Opaque == "" &&
		req.URL.Path == t.extra.Path && req.URL.EscapedPath() == t.extra.EscapedPath()
	if !extra && (req.URL.Scheme != t.base.Scheme || !strings.EqualFold(req.URL.Host, t.base.Host) ||
		(req.Host != "" && !strings.EqualFold(req.Host, t.base.Host)) || req.URL.User != nil || req.URL.Opaque != "" ||
		!safeInstallationPath(req.URL.Path) || !strings.HasPrefix(req.URL.Path, prefix+"/") ||
		!strings.HasPrefix(req.URL.EscapedPath(), escapedPrefix+"/")) {
		return nil, errors.New("refusing to send GitHub App credentials outside the configured URL scope")
	}
	if t.git {
		switch strings.TrimPrefix(req.URL.EscapedPath(), escapedPrefix) {
		case "/info/refs", "/git-upload-pack", "/git-receive-pack":
		default:
			return nil, errors.New("refusing to send GitHub App credentials outside Git Smart HTTP endpoints")
		}
	}
	token, err := t.tokens.accessToken(req.Context())
	if err != nil {
		return nil, err
	}
	request := req.Clone(req.Context())
	if t.git {
		request.SetBasicAuth("x-access-token", token)
	} else {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	forwarded = true
	response, err := t.next.RoundTrip(request)
	if err != nil {
		if limit, ok := ratelimit.AsError(err); ok {
			return nil, limit
		}
		// A host-provided transport can include authenticated request details
		// in an error. Only preserve context cancellation and deadline signals.
		if cause := req.Context().Err(); cause != nil {
			return nil, cause
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, context.DeadlineExceeded
		}
		if errors.Is(err, context.Canceled) {
			return nil, context.Canceled
		}
		return nil, errors.New("GitHub App HTTP request failed")
	}
	return response, nil
}
