package scm

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// APIReader performs restricted read-only REST requests.
// Owner: group G4 (gh api).
type APIReader interface {
	// APIGet issues a GET for Path, an API-relative path such as
	// "repos/owner/name/pulls" that the caller has already validated and
	// authorized. Implementations reject any path that escapes the API root
	// and never follow redirects. A response with an error status is
	// returned, not reported as an error, so callers can show its body.
	APIGet(ctx context.Context, req APIRequest) (*APIResponse, error)
}

// APIVersion is the REST API version the GitHub provider sends with every
// request (X-GitHub-Api-Version).
const APIVersion = "2022-11-28"

// APIRequest is a restricted REST GET.
type APIRequest struct {
	// Path is API-relative and already percent-encoded, without a query.
	Path  string
	Query url.Values
	// Accept optionally overrides the media type; it must be one of
	// APIMediaTypes.
	Accept string
	// MaxBytes bounds the response body; zero selects the provider default.
	// A longer body fails the request.
	MaxBytes int64
}

// APIResponse is a REST response. Header holds only the headers safe to show
// an agent (see APIResponseHeaders).
type APIResponse struct {
	// Proto is the response protocol, such as "HTTP/2.0".
	Proto      string
	StatusCode int
	Header     http.Header
	Body       []byte
	// NextPath is the API-relative, percent-encoded path of the next page,
	// if any, from the response's Link header; NextQuery is its query.
	NextPath  string
	NextQuery url.Values
}

// APIMediaTypes are the Accept values gh api may request: GitHub's JSON,
// raw, text, HTML, full, diff, patch and SHA media types.
var APIMediaTypes = func() []string {
	types := []string{"*/*", "application/json"}
	for _, version := range []string{"", ".v3"} {
		base := "application/vnd.github" + version
		types = append(types, base+"+json", base+".raw", base+".diff", base+".patch", base+".sha", base+".html")
		for _, kind := range []string{"raw", "text", "html", "full", "object", "star"} {
			types = append(types, base+"."+kind+"+json")
		}
	}
	return types
}()

// AllowedAPIMediaType reports whether accept is in APIMediaTypes, ignoring
// case and surrounding space.
func AllowedAPIMediaType(accept string) bool {
	return slices.Contains(APIMediaTypes, strings.ToLower(strings.TrimSpace(accept)))
}

// APIResponseHeaders are the canonical names of the response headers shown
// to an agent. Others, such as OAuth scope and token expiration headers, are
// dropped.
var APIResponseHeaders = []string{
	"Cache-Control", "Content-Length", "Content-Type", "Date", "Etag", "Last-Modified", "Link", "Vary",
	"X-Github-Api-Version-Selected", "X-Github-Media-Type", "X-Github-Request-Id",
	"X-Ratelimit-Limit", "X-Ratelimit-Remaining", "X-Ratelimit-Reset", "X-Ratelimit-Resource", "X-Ratelimit-Used",
}
