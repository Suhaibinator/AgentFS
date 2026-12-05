package github

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/Suhaibinator/AgentFS/scm"
)

// Owner: group G4 (gh api). APIGet issues only GET requests below the
// configured API root, with the provider's client and credentials, and
// never follows redirects.

// defaultAPIMaxBytes bounds a gh api response body.
const defaultAPIMaxBytes = 32 << 20

// APIGet implements scm.APIReader.
func (p *Provider) APIGet(ctx context.Context, req scm.APIRequest) (*scm.APIResponse, error) {
	path := strings.TrimPrefix(req.Path, "/")
	if path == "" || strings.ContainsAny(path, "?#\\") || strings.HasPrefix(path, "/") {
		return nil, fmt.Errorf("invalid GitHub API path: %w", fs.ErrInvalid)
	}
	header := http.Header{}
	if req.Accept != "" {
		if !scm.AllowedAPIMediaType(req.Accept) {
			return nil, fmt.Errorf("media type %q is not allowed", req.Accept)
		}
		header.Set("Accept", strings.TrimSpace(req.Accept))
	}
	limit := req.MaxBytes
	if limit <= 0 {
		limit = defaultAPIMaxBytes
	}
	raw, err := p.client.Get(ctx, "/"+path, req.Query, header, limit)
	if err != nil {
		return nil, err
	}
	if raw.Truncated {
		return nil, fmt.Errorf("the API response exceeds %d bytes", limit)
	}
	out := &scm.APIResponse{Proto: raw.Proto, StatusCode: raw.StatusCode, Header: http.Header{}, Body: raw.Body}
	for _, name := range scm.APIResponseHeaders {
		if values := raw.Header.Values(name); len(values) > 0 {
			out.Header[name] = append([]string(nil), values...)
		}
	}
	if next := nextLink(raw.Header); next != "" && raw.StatusCode < 300 {
		out.NextPath, out.NextQuery, err = p.apiRelative(next)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

var linkPattern = regexp.MustCompile(`<([^>]+)>;\s*rel="([^"]+)"`)

// nextLink returns the rel="next" URL of a Link header, as gh's
// findNextPage does.
func nextLink(header http.Header) string {
	for _, m := range linkPattern.FindAllStringSubmatch(header.Get("Link"), -1) {
		if len(m) > 2 && m[2] == "next" {
			return m[1]
		}
	}
	return ""
}

// apiRelative converts an absolute API URL from a Link header into an
// API-relative path and query. Links to any other origin or outside the API
// root are refused.
func (p *Provider) apiRelative(link string) (string, url.Values, error) {
	base, err := p.client.Endpoint("/")
	if err != nil {
		return "", nil, err
	}
	refused := errors.New("GitHub returned a pagination link outside the API")
	u, err := url.Parse(link)
	if err != nil || u.Scheme != base.Scheme || !strings.EqualFold(u.Host, base.Host) || u.User != nil || u.Fragment != "" {
		return "", nil, refused
	}
	rel, ok := strings.CutPrefix(u.EscapedPath(), base.EscapedPath())
	if !ok || rel == "" {
		return "", nil, refused
	}
	return rel, u.Query(), nil
}
