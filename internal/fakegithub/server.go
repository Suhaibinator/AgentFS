// Package fakegithub is an in-memory GitHub REST and GraphQL server for
// tests. It serves through an http.RoundTripper, so tests never open a
// socket or reach the network, and records every request for assertions.
//
// Handlers are registered per domain by the files server_*.go
// (repo/users, comments, pulls, pulls_write, issues, runs, api). REST routes
// use net/http ServeMux patterns; GraphQL operations are dispatched by the
// operation name in the query ("query PullRequestList(...)"), as cli/cli's
// httpmock does, and receive the decoded variables.
package fakegithub

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// Token is the bearer token the fake accepts by default.
const Token = "fake-github-token"

// RESTHandler serves one REST route. It runs with the server lock held, so
// it may read and change the model directly.
type RESTHandler func(s *Server, w http.ResponseWriter, r *http.Request)

// GraphQLHandler serves one GraphQL operation. It runs with the server lock
// held. It returns the value of "data", or an error rendered as a GraphQL
// error (use GraphQLErrors for typed errors such as NOT_FOUND).
type GraphQLHandler func(s *Server, query string, variables map[string]any) (any, error)

var (
	restRoutes     = map[string]RESTHandler{}
	graphQLHandles = map[string]GraphQLHandler{}
)

// HandleREST registers a REST route for every server, for example
// "GET /repos/{owner}/{repo}/pulls". Call it from an init function.
func HandleREST(pattern string, handler RESTHandler) {
	if _, ok := restRoutes[pattern]; ok {
		panic("fakegithub: duplicate REST route " + pattern)
	}
	restRoutes[pattern] = handler
}

// HandleGraphQL registers a GraphQL operation by name. Call it from an init
// function.
func HandleGraphQL(operation string, handler GraphQLHandler) {
	if _, ok := graphQLHandles[operation]; ok {
		panic("fakegithub: duplicate GraphQL operation " + operation)
	}
	graphQLHandles[operation] = handler
}

// Request is a recorded request.
type Request struct {
	Method string
	Host   string
	Path   string
	Query  url.Values
	Header http.Header
	Body   string
	// Operation is the GraphQL operation name, if any.
	Operation string
	Variables map[string]any
	Status    int
}

// IsWrite reports whether the request changes state: a non-GET REST request
// or a GraphQL mutation.
func (r Request) IsWrite() bool {
	if r.Operation != "" {
		return r.isMutation()
	}
	return r.Method != http.MethodGet && r.Method != http.MethodHead
}

func (r Request) isMutation() bool {
	var body struct {
		Query string `json:"query"`
	}
	_ = json.Unmarshal([]byte(r.Body), &body)
	return strings.HasPrefix(strings.TrimSpace(body.Query), "mutation")
}

// Server is the fake. Create it with New.
type Server struct {
	// APIURL is the REST root the provider should use.
	APIURL string
	// Host is the API host requests must target.
	Host string
	// WebHost is the host used in html_url and url fields.
	WebHost string

	mu       sync.Mutex
	t        testing.TB
	mux      *http.ServeMux
	prefix   string
	token    string
	requests []Request
	drops    []drop
	failures []failure
	now      time.Time
	nextID   int64

	// Model is the in-memory state. Lock with Lock/Unlock when changing it
	// while requests may run.
	Users  map[string]*User
	Viewer string
	// App, when set, makes GET /app return this slug (App installations).
	AppSlug string
	Repos   map[string]*Repo
}

// Option configures New.
type Option func(*Server)

// WithEnterprise serves the GitHub Enterprise Server layout at host:
// REST below /api/v3 and GraphQL at /api/graphql.
func WithEnterprise(host string) Option {
	return func(s *Server) {
		s.Host, s.WebHost, s.prefix = host, host, "/api/v3"
		s.APIURL = "https://" + host + "/api/v3"
	}
}

// New returns a fake for api.github.com with a viewer named "monalisa".
func New(t testing.TB, options ...Option) *Server {
	s := &Server{
		APIURL: "https://api.github.com", Host: "api.github.com", WebHost: "github.com",
		t: t, token: Token, now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), nextID: 1000,
		Users: map[string]*User{}, Repos: map[string]*Repo{},
	}
	for _, option := range options {
		option(s)
	}
	s.mux = http.NewServeMux()
	patterns := make([]string, 0, len(restRoutes))
	for pattern := range restRoutes {
		patterns = append(patterns, pattern)
	}
	sort.Strings(patterns)
	for _, pattern := range patterns {
		handler := restRoutes[pattern]
		method, path, _ := strings.Cut(pattern, " ")
		s.mux.HandleFunc(method+" "+s.prefix+path, func(w http.ResponseWriter, r *http.Request) { handler(s, w, r) })
	}
	graphqlPath := "/graphql"
	if s.prefix != "" {
		graphqlPath = "/api/graphql"
	}
	s.mux.HandleFunc("POST "+graphqlPath, s.serveGraphQL)
	s.AddUser("monalisa", "Mona Lisa Octocat")
	s.Viewer = "monalisa"
	return s
}

// SetToken changes the accepted bearer token.
func (s *Server) SetToken(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.token = token
}

// Lock and Unlock guard the model.
func (s *Server) Lock()   { s.mu.Lock() }
func (s *Server) Unlock() { s.mu.Unlock() }

// Now returns the fake clock. Each write advances it by one second.
func (s *Server) Now() time.Time { return s.now }

// SetNow sets the fake clock.
func (s *Server) SetNow(t time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.now = t.UTC()
}

// Tick advances the clock and returns the new time. Call with the lock held
// (handlers already hold it).
func (s *Server) Tick() time.Time {
	s.now = s.now.Add(time.Second)
	return s.now
}

// NextID returns a fresh numeric ID. Call with the lock held.
func (s *Server) NextID() int64 {
	s.nextID++
	return s.nextID
}

// Client returns an HTTP client whose transport serves this fake.
func (s *Server) Client() *http.Client { return &http.Client{Transport: s} }

type drop struct {
	method, path string
}

type failure struct {
	method, path string
	status       int
	header       http.Header
	body         string
}

// DropResponse makes the next matching request run normally and then fail
// in transport, as if the connection dropped after GitHub accepted it. Path
// is the request path without the API prefix.
func (s *Server) DropResponse(method, path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drops = append(s.drops, drop{method, path})
}

// FailNext makes the next matching request return status and body without
// running its handler.
func (s *Server) FailNext(method, path string, status int, body string) {
	s.FailNextWithHeader(method, path, status, nil, body)
}

// FailNextWithHeader is FailNext with response headers, such as GitHub's
// retry-after and x-ratelimit-* headers.
func (s *Server) FailNextWithHeader(method, path string, status int, header http.Header, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures = append(s.failures, failure{method, path, status, header.Clone(), body})
}

// RoundTrip implements http.RoundTripper. A request for any other host
// fails the test.
func (s *Server) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		var err error
		body, err = io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil {
			return nil, err
		}
	}
	if req.URL.Scheme != "https" || !strings.EqualFold(req.URL.Host, s.Host) {
		s.t.Errorf("fakegithub: request to unexpected origin %s://%s", req.URL.Scheme, req.URL.Host)
		return nil, errors.New("fakegithub: unexpected origin")
	}
	if err := req.Context().Err(); err != nil {
		return nil, err
	}
	record := Request{
		Method: req.Method, Host: req.URL.Host, Path: strings.TrimPrefix(req.URL.Path, s.prefix),
		Query: req.URL.Query(), Header: req.Header.Clone(), Body: string(body),
	}
	if strings.HasSuffix(req.URL.Path, "/graphql") {
		var payload struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		_ = json.Unmarshal(body, &payload)
		record.Operation = operationName(payload.Query)
		record.Variables = payload.Variables
	}
	recorder := httptest.NewRecorder()
	inner := req.Clone(req.Context())
	inner.Body = io.NopCloser(bytes.NewReader(body))
	inner.RequestURI = req.URL.RequestURI()

	s.mu.Lock()
	dropped := false
	if s.consumeFailure(record, recorder) {
		// served by the failure
	} else if req.Header.Get("Authorization") != "Bearer "+s.token {
		writeJSON(recorder, http.StatusUnauthorized, map[string]string{"message": "Bad credentials"})
	} else {
		s.mux.ServeHTTP(recorder, inner)
		dropped = s.consumeDrop(record)
	}
	record.Status = recorder.Code
	s.requests = append(s.requests, record)
	s.mu.Unlock()
	if dropped {
		return nil, errors.New("fakegithub: connection dropped after the request was accepted")
	}
	return recorder.Result(), nil
}

func (s *Server) consumeFailure(record Request, w http.ResponseWriter) bool {
	for i, f := range s.failures {
		if f.method == record.Method && f.path == record.Path {
			s.failures = append(s.failures[:i], s.failures[i+1:]...)
			w.Header().Set("Content-Type", "application/json")
			for name, values := range f.header {
				w.Header()[http.CanonicalHeaderKey(name)] = values
			}
			w.WriteHeader(f.status)
			_, _ = io.WriteString(w, f.body)
			return true
		}
	}
	return false
}

func (s *Server) consumeDrop(record Request) bool {
	for i, d := range s.drops {
		if d.method == record.Method && d.path == record.Path {
			s.drops = append(s.drops[:i], s.drops[i+1:]...)
			return true
		}
	}
	return false
}

// Requests returns a copy of the recorded requests.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

// ResetRequests clears the recorded requests.
func (s *Server) ResetRequests() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = nil
}

// Writes returns the recorded requests that change state.
func (s *Server) Writes() []Request {
	var writes []Request
	for _, r := range s.Requests() {
		if r.IsWrite() {
			writes = append(writes, r)
		}
	}
	return writes
}

// Count returns the number of recorded requests with method whose path
// matches the ServeMux-style pattern, where {name} matches one segment.
func (s *Server) Count(method, pattern string) int {
	re := patternRegexp(pattern)
	n := 0
	for _, r := range s.Requests() {
		if r.Method == method && re.MatchString(r.Path) {
			n++
		}
	}
	return n
}

// Operations returns the GraphQL operation names in request order.
func (s *Server) Operations() []string {
	var ops []string
	for _, r := range s.Requests() {
		if r.Operation != "" {
			ops = append(ops, r.Operation)
		}
	}
	return ops
}

func patternRegexp(pattern string) *regexp.Regexp {
	var b strings.Builder
	b.WriteString("^")
	for _, part := range regexp.MustCompile(`\{[^}]+\}|[^{]+`).FindAllString(pattern, -1) {
		if strings.HasPrefix(part, "{") {
			b.WriteString("[^/]+")
		} else {
			b.WriteString(regexp.QuoteMeta(part))
		}
	}
	b.WriteString("$")
	return regexp.MustCompile(b.String())
}

var operationPattern = regexp.MustCompile(`^\s*(?:query|mutation)\s+([A-Za-z_][A-Za-z0-9_]*)`)

func operationName(query string) string {
	if m := operationPattern.FindStringSubmatch(query); m != nil {
		return m[1]
	}
	return "anonymous"
}

// GraphQLErrors is a GraphQL error response.
type GraphQLErrors []GraphQLErrorItem

// GraphQLErrorItem is one GraphQL error.
type GraphQLErrorItem struct {
	Type    string `json:"type,omitempty"`
	Message string `json:"message"`
	Path    []any  `json:"path,omitempty"`
}

func (e GraphQLErrors) Error() string {
	messages := make([]string, len(e))
	for i, item := range e {
		messages[i] = item.Message
	}
	return strings.Join(messages, "; ")
}

func (s *Server) serveGraphQL(w http.ResponseWriter, r *http.Request) {
	var payload struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"message": "Problems parsing JSON"})
		return
	}
	name := operationName(payload.Query)
	handler := graphQLHandles[name]
	if handler == nil {
		s.t.Errorf("fakegithub: unhandled GraphQL operation %q", name)
		writeJSON(w, http.StatusOK, map[string]any{"errors": []GraphQLErrorItem{{Message: "unhandled operation " + name}}})
		return
	}
	data, err := handler(s, payload.Query, payload.Variables)
	if err != nil {
		var typed GraphQLErrors
		if !errors.As(err, &typed) {
			typed = GraphQLErrors{{Message: err.Error()}}
		}
		writeJSON(w, http.StatusOK, map[string]any{"data": data, "errors": typed})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data})
}

// writeJSON writes a JSON response.
func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// WriteJSON writes a JSON response from a handler.
func WriteJSON(w http.ResponseWriter, status int, value any) { writeJSON(w, status, value) }

// NotFound writes GitHub's REST 404 body.
func NotFound(w http.ResponseWriter) {
	writeJSON(w, http.StatusNotFound, map[string]string{"message": "Not Found", "documentation_url": "https://docs.github.com/rest"})
}

// ValidationFailed writes a REST 422 with the given error messages.
func ValidationFailed(w http.ResponseWriter, messages ...string) {
	errs := make([]map[string]string, len(messages))
	for i, m := range messages {
		errs[i] = map[string]string{"resource": "Issue", "code": "custom", "message": m}
	}
	writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"message": "Validation Failed", "errors": errs})
}

// DecodeBody decodes a JSON request body into v.
func DecodeBody(r *http.Request, v any) error {
	return json.NewDecoder(r.Body).Decode(v)
}

// WebURL returns the web URL for a path such as "OWNER/REPO/pull/1".
func (s *Server) WebURL(path string) string {
	return "https://" + s.WebHost + "/" + strings.TrimPrefix(path, "/")
}

// APIURLFor returns the REST URL for an API-relative path.
func (s *Server) APIURLFor(path string) string {
	return s.APIURL + "/" + strings.TrimPrefix(path, "/")
}

// Fatalf reports a fake misuse.
func (s *Server) Fatalf(format string, args ...any) {
	s.t.Helper()
	s.t.Fatalf("fakegithub: "+format, args...)
}
