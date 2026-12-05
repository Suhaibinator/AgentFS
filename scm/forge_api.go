package scm

import (
	"context"
	"net/http"
	"net/url"
)

// APIReader performs restricted read-only REST requests.
// Owner: group G4 (gh api).
type APIReader interface {
	// APIGet issues a GET for Path, an API-relative path such as
	// "repos/owner/name/pulls" that the caller has already validated and
	// authorized. Implementations reject any path that escapes the API root.
	APIGet(ctx context.Context, req APIRequest) (*APIResponse, error)
}

// APIRequest is a restricted REST GET.
type APIRequest struct {
	Path  string
	Query url.Values
	// Accept optionally overrides the media type from a host-approved list.
	Accept string
	// MaxBytes bounds the response body; zero selects the provider default.
	MaxBytes int64
}

// APIResponse is a REST response. Header holds only the headers safe to show
// an agent (for example Link and Content-Type).
type APIResponse struct {
	StatusCode int
	Header     http.Header
	Body       []byte
	// NextPath is the API-relative path and query of the next page, if any.
	NextPath  string
	NextQuery url.Values
}
