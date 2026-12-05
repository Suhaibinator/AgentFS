package rest

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
)

// RawResponse is an API response returned whatever its status.
type RawResponse struct {
	Proto      string
	StatusCode int
	Header     http.Header
	Body       []byte
	// Truncated reports that the body exceeded the caller's limit and Body
	// holds only its first maxBytes.
	Truncated bool
}

// Get sends a GET request for an API-relative path and returns the response
// whatever its status, without following redirects. header adds to or
// replaces the client's default headers (for example Accept). At most
// maxBytes of the body are read.
func (c *Client) Get(ctx context.Context, path string, query url.Values, header http.Header, maxBytes int64) (*RawResponse, error) {
	endpoint, err := c.endpoint(path, query)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return nil, errors.New("could not create SCM API request")
	}
	req.Header = c.headers.Clone()
	for name, values := range header {
		req.Header[http.CanonicalHeaderKey(name)] = append([]string(nil), values...)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, requestError(ctx, err, "SCM API request failed")
	}
	defer resp.Body.Close()
	return ReadRaw(ctx, resp, maxBytes)
}

// ReadRaw reads at most maxBytes of resp's body into a RawResponse. The
// caller closes the body.
func ReadRaw(ctx context.Context, resp *http.Response, maxBytes int64) (*RawResponse, error) {
	if maxBytes <= 0 || maxBytes > maxResponseBytes {
		maxBytes = maxResponseBytes
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, requestError(ctx, err, "could not read SCM API response")
	}
	out := &RawResponse{Proto: resp.Proto, StatusCode: resp.StatusCode, Header: resp.Header, Body: data}
	if int64(len(data)) > maxBytes {
		out.Body, out.Truncated = data[:maxBytes], true
	}
	return out, nil
}
