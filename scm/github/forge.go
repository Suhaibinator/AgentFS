package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Suhaibinator/AgentFS/internal/asciisanitize"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/internal/rest"
)

// The Forge methods are split by domain: forge_repo.go, forge_comments.go,
// forge_pulls.go, forge_pulls_write.go, forge_issues.go, forge_runs.go and
// forge_api.go. Requests go only to the configured API endpoint through the
// provider's HTTP client, which carries the host's credentials.
//
// As GitHub CLI's HTTP client does, every JSON response a Forge method
// decodes passes through asciisanitize.JSON first, so control characters in
// titles, bodies, comments and names reach callers in caret notation and
// cannot drive a terminal.
var (
	_ scm.Forge             = (*Provider)(nil)
	_ scm.Commenter         = (*Provider)(nil)
	_ scm.PullRequestReader = (*Provider)(nil)
	_ scm.PullRequestWriter = (*Provider)(nil)
	_ scm.IssueTracker      = (*Provider)(nil)
	_ scm.RunReader         = (*Provider)(nil)
	_ scm.APIReader         = (*Provider)(nil)
)

type forgeState struct {
	graphql *rest.Client
	webHost string
	// viewer overrides the /user lookup, for example for App installations
	// whose tokens cannot read /user.
	viewer func(context.Context) (scm.Actor, error)
	method string

	mu     sync.Mutex
	cached *scm.Actor
	// logs enables Actions log downloads (forge_runs.go); guarded by mu.
	logs *logDownloads
}

// graphQLRoot returns the root that "/graphql" is appended to. GitHub
// Enterprise Server serves GraphQL at /api/graphql next to the /api/v3 REST
// root; elsewhere it is /graphql below the API root.
func graphQLRoot(baseURL string) string {
	trimmed := strings.TrimSuffix(baseURL, "/")
	if root, ok := strings.CutSuffix(trimmed, "/api/v3"); ok {
		return root + "/api"
	}
	return trimmed
}

// defaultWebHost maps an API root to the host that appears in repository
// URLs: api.github.com serves github.com, api.TENANT.ghe.com serves
// TENANT.ghe.com, and Enterprise Server shares its API host.
func defaultWebHost(baseURL string) string {
	u, err := url.Parse(baseURL)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Host)
	switch {
	case host == "api.github.com":
		return "github.com"
	case strings.HasPrefix(host, "api.") && strings.HasSuffix(host, ".ghe.com"):
		return strings.TrimPrefix(host, "api.")
	}
	return host
}

func (p *Provider) initForge(baseURL string, client *http.Client, headers http.Header) error {
	graphql, err := rest.New(graphQLRoot(baseURL), client, headers)
	if err != nil {
		return err
	}
	p.forge.graphql = graphql
	p.forge.webHost = defaultWebHost(baseURL)
	p.forge.method = "token"
	return nil
}

// WithForgeHost overrides the web host used in repository URLs and
// HOST/OWNER/REPO selectors, for example when an Enterprise Server's web and
// API hosts differ. Call it before serving requests.
func (p *Provider) WithForgeHost(host string) error {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" || strings.ContainsAny(host, "/@?#\\ \t\r\n") {
		return errors.New("invalid GitHub web host")
	}
	p.forge.webHost = host
	return nil
}

// ForgeHost implements scm.Forge.
func (p *Provider) ForgeHost() string { return p.forge.webHost }

// Viewer implements scm.Forge. The identity is cached for the provider's
// lifetime because it is fixed by its credentials.
func (p *Provider) Viewer(ctx context.Context) (scm.Actor, error) {
	p.forge.mu.Lock()
	cached := p.forge.cached
	p.forge.mu.Unlock()
	if cached != nil {
		return *cached, nil
	}
	var actor scm.Actor
	var err error
	if p.forge.viewer != nil {
		actor, err = p.forge.viewer(ctx)
	} else {
		var user restUser
		_, err = p.api(ctx, http.MethodGet, "/user", nil, nil, &user)
		actor = user.actor()
	}
	if err != nil {
		return scm.Actor{}, fmt.Errorf("could not determine the authenticated GitHub account: %w", err)
	}
	if actor.Login == "" {
		return scm.Actor{}, errors.New("GitHub returned no login for the authenticated account")
	}
	p.forge.mu.Lock()
	p.forge.cached = &actor
	p.forge.mu.Unlock()
	return actor, nil
}

// AuthStatus implements scm.Forge without exposing the credential.
func (p *Provider) AuthStatus(ctx context.Context) (scm.AuthStatus, error) {
	status := scm.AuthStatus{Host: p.forge.webHost, Method: p.forge.method}
	viewer, err := p.Viewer(ctx)
	if err != nil {
		return status, err
	}
	status.Login = viewer.Login
	return status, nil
}

// restUser is the REST representation of a user, bot or app actor.
type restUser struct {
	Login  string `json:"login"`
	ID     int64  `json:"id"`
	NodeID string `json:"node_id"`
	Name   string `json:"name"`
	Type   string `json:"type"`
}

func (u restUser) actor() scm.Actor {
	return scm.Actor{ID: u.NodeID, Login: u.Login, Name: u.Name, IsBot: u.Type == "Bot", DatabaseID: u.ID, Type: u.Type}
}

func splitRepo(repo string) (owner, name string, err error) {
	if _, err := repoPath(repo); err != nil {
		return "", "", err
	}
	owner, name, _ = strings.Cut(repo, "/")
	return owner, name, nil
}

// GraphQLError carries the messages of a GraphQL error response, formatted
// as gh formats them.
type GraphQLError struct {
	Errors []GraphQLErrorItem
}

// GraphQLErrorItem is one entry of a GraphQL errors array.
type GraphQLErrorItem struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Path    []any  `json:"path"`
}

func (e *GraphQLError) Error() string {
	lines := make([]string, 0, len(e.Errors))
	for _, item := range e.Errors {
		path := make([]string, 0, len(item.Path))
		for _, part := range item.Path {
			path = append(path, fmt.Sprint(part))
		}
		line := item.Message
		if len(path) > 0 {
			line += " (" + strings.Join(path, ".") + ")"
		}
		lines = append(lines, line)
	}
	return "GraphQL: " + strings.Join(lines, ", ")
}

// Unwrap lets callers test a NOT_FOUND response with errors.Is(err,
// fs.ErrNotExist).
func (e *GraphQLError) Unwrap() error {
	for _, item := range e.Errors {
		if item.Type == "NOT_FOUND" {
			return fs.ErrNotExist
		}
	}
	return nil
}

// graphQL posts a query to the GraphQL endpoint beside the configured REST
// root and decodes data into out. A response with errors returns a
// *GraphQLError even when partial data was decoded.
func (p *Provider) graphQL(ctx context.Context, query string, variables map[string]any, out any) error {
	var response struct {
		Data   json.RawMessage    `json:"data"`
		Errors []GraphQLErrorItem `json:"errors"`
	}
	body := map[string]any{"query": query}
	if len(variables) > 0 {
		body["variables"] = variables
	}
	var raw []byte
	if _, err := p.forge.graphql.Do(ctx, http.MethodPost, "/graphql", nil, body, &raw); err != nil {
		return httpError(p.forge.graphql, "/graphql", err)
	}
	if err := json.Unmarshal(asciisanitize.JSON(raw), &response); err != nil {
		return errors.New("could not decode SCM API response")
	}
	if out != nil && len(response.Data) > 0 && string(response.Data) != "null" {
		if err := json.Unmarshal(response.Data, out); err != nil {
			return errors.New("could not decode GitHub GraphQL response")
		}
	}
	if len(response.Errors) > 0 {
		return &GraphQLError{Errors: response.Errors}
	}
	return nil
}

// apiTime parses an optional RFC 3339 timestamp.
func apiTime(value string) *time.Time {
	if value == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return nil
	}
	return &t
}

// api sends a REST request for a Forge operation. Status errors become
// *scm.HTTPError, formatted as gh formats them; 404 still matches
// fs.ErrNotExist.
// JSON responses are sanitized before they are decoded into out; a *[]byte
// out receives the raw body.
func (p *Provider) api(ctx context.Context, method, endpoint string, query url.Values, in, out any) (http.Header, error) {
	if _, isRaw := out.(*[]byte); isRaw || out == nil {
		header, err := p.client.Do(ctx, method, endpoint, query, in, out)
		return header, httpError(p.client, endpoint, err)
	}
	var raw []byte
	header, err := p.client.Do(ctx, method, endpoint, query, in, &raw)
	if err != nil {
		return header, httpError(p.client, endpoint, err)
	}
	if err := json.Unmarshal(asciisanitize.JSON(raw), out); err != nil {
		return header, errors.New("could not decode SCM API response")
	}
	return header, nil
}

func httpError(client *rest.Client, endpoint string, err error) error {
	status := rest.Status(err)
	if status == 0 {
		return err
	}
	target := endpoint
	if u, uerr := client.Endpoint(endpoint); uerr == nil {
		u.User, u.RawQuery, u.Fragment = nil, "", ""
		target = u.String()
	}
	return &scm.HTTPError{StatusCode: status, Message: asciisanitize.Text(strings.Join(rest.Messages(err), "\n")), URL: target}
}
