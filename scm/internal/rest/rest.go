// Package rest provides the HTTP transport shared by the SCM adapters.
package rest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/Suhaibinator/AgentFS/scm"
)

const maxResponseBytes = 64 << 20

// Client sends requests to a single host-provided API endpoint.
type Client struct {
	base    *url.URL
	http    *http.Client
	headers http.Header
}

// New constructs a client with optional default headers. The caller may supply
// an authenticated transport through its HTTP client.
func New(baseURL string, client *http.Client, headers ...http.Header) (*Client, error) {
	base, err := url.Parse(baseURL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") ||
		base.Hostname() == "" || base.Opaque != "" || base.User != nil ||
		base.RawQuery != "" || base.ForceQuery || strings.Contains(baseURL, "#") {
		return nil, errors.New("invalid SCM API base URL")
	}

	if client == nil {
		client = http.DefaultClient
	}
	configured := *client
	// A transport or custom header may attach credentials to every request.
	configured.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	defaults := make(http.Header)
	for _, header := range headers {
		for name, values := range header {
			defaults[http.CanonicalHeaderKey(name)] = append([]string(nil), values...)
		}
	}
	return &Client{base: base, http: &configured, headers: defaults}, nil
}

// Path builds an API-relative path from decoded segments.
func Path(segments ...string) string {
	escaped := make([]string, len(segments))
	for i, segment := range segments {
		escaped[i] = url.PathEscape(segment)
	}
	return "/" + strings.Join(escaped, "/")
}

// Endpoint resolves an API-relative path against the configured API URL.
func (c *Client) Endpoint(path string) (*url.URL, error) {
	return c.endpoint(path, nil)
}

// Do makes an API request with an optional JSON body. It decodes a successful
// response as JSON, or returns the raw body when out is a *[]byte.
func (c *Client) Do(ctx context.Context, method, path string, query url.Values, body, out any) (http.Header, error) {
	endpoint, err := c.endpoint(path, query)
	if err != nil {
		return nil, err
	}
	var requestBody io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, errors.New("could not encode SCM API request")
		}
		requestBody = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), requestBody)
	if err != nil {
		return nil, errors.New("could not create SCM API request")
	}
	req.Header = c.headers.Clone()
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, requestError(ctx, err, "SCM API request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return resp.Header, &statusError{code: resp.StatusCode, messages: errorMessages(resp)}
	}
	if out == nil {
		return resp.Header, nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return resp.Header, requestError(ctx, err, "could not read SCM API response")
	}
	if len(data) > maxResponseBytes {
		return resp.Header, errors.New("SCM API response exceeds size limit")
	}
	if raw, ok := out.(*[]byte); ok && raw != nil {
		*raw = data
	} else if err := json.Unmarshal(data, out); err != nil {
		return resp.Header, errors.New("could not decode SCM API response")
	}
	return resp.Header, nil
}

func (c *Client) endpoint(path string, query url.Values) (*url.URL, error) {
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || strings.ContainsAny(path, "?#") {
		return nil, errors.New("invalid SCM API path")
	}
	decoded, err := url.PathUnescape(path)
	if err != nil || strings.ContainsAny(decoded, "\\\x00") {
		return nil, errors.New("invalid SCM API path")
	}
	for part := range strings.SplitSeq(decoded, "/") {
		if part == "." || part == ".." {
			return nil, errors.New("invalid SCM API path")
		}
	}
	endpoint := *c.base
	endpoint.Path = strings.TrimSuffix(endpoint.Path, "/") + decoded
	endpoint.RawPath = strings.TrimSuffix(c.base.EscapedPath(), "/") + path
	endpoint.RawQuery = query.Encode()
	return &endpoint, nil
}

func requestError(ctx context.Context, err error, message string) error {
	// A rate limit the transport could not wait out carries no URL or
	// credential, and the host needs its RetryAt.
	if limit, ok := errors.AsType[*scm.RateLimitError](err); ok {
		return limit
	}
	// Transport and decoding errors can include credentials or request URLs.
	if cause := ctx.Err(); cause != nil {
		return fmt.Errorf("%s: %w", message, cause)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s: %w", message, context.DeadlineExceeded)
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%s: %w", message, context.Canceled)
	}
	return errors.New(message)
}

type statusError struct {
	code     int
	messages []string
}

// maxErrorBodyBytes bounds the error response read for API messages.
const maxErrorBodyBytes = 64 << 10

// errorMessages extracts the human-readable messages of a GitHub, GitLab or
// Gitea style JSON error body. Only message strings are kept; URLs and other
// fields are dropped. A body that is not JSON comes from a proxy in front of
// the API, such as a rate limiter or firewall, and is reported as such with
// the first line of a plain-text body.
func errorMessages(resp *http.Response) []string {
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
	if err != nil {
		return nil
	}
	if proxy := proxyMessage(resp.Header.Get("Content-Type"), data); proxy != "" {
		return []string{proxy}
	}
	var parsed struct {
		Message string            `json:"message"`
		Errors  []json.RawMessage `json:"errors"`
	}
	if json.Unmarshal(data, &parsed) != nil {
		return nil
	}
	var messages []string
	if parsed.Message != "" {
		messages = append(messages, parsed.Message)
	}
	for _, raw := range parsed.Errors {
		var item struct {
			Message string `json:"message"`
			Code    string `json:"code"`
			Field   string `json:"field"`
		}
		var text string
		if json.Unmarshal(raw, &item) == nil {
			text = item.Message
			if text == "" && item.Code != "" {
				text = strings.TrimSpace(item.Field + " " + item.Code)
			}
		} else if json.Unmarshal(raw, &text) != nil {
			continue
		}
		if text != "" {
			messages = append(messages, text)
		}
	}
	return messages
}

// proxyMessage describes a non-JSON error body, or returns "" for a JSON or
// empty one.
func proxyMessage(contentType string, body []byte) string {
	trimmed := bytes.TrimSpace(body)
	mediaType, _, _ := mime.ParseMediaType(contentType)
	if len(trimmed) == 0 || mediaType == "application/json" || strings.HasSuffix(mediaType, "+json") ||
		(mediaType == "" && json.Valid(trimmed)) {
		return ""
	}
	if mediaType == "" {
		mediaType = "unknown content type"
	}
	message := "proxy response (" + mediaType + ")"
	if mediaType == "text/plain" {
		line, _, _ := bytes.Cut(trimmed, []byte("\n"))
		text := strings.Map(func(r rune) rune {
			if r < ' ' || r == 0x7f || r == utf8.RuneError {
				return -1
			}
			return r
		}, string(line))
		if runes := []rune(text); len(runes) > 200 {
			text = string(runes[:200]) + "..."
		}
		if text != "" {
			message += ": " + text
		}
	}
	return message
}

// Messages returns the messages from an API error response body, if any.
func Messages(err error) []string {
	if status, ok := errors.AsType[*statusError](err); ok {
		return status.messages
	}
	return nil
}

func (e *statusError) Error() string {
	return fmt.Sprintf("SCM API returned HTTP %d", e.code)
}

// Status returns the API response status, or zero for other errors.
func Status(err error) int {
	if status, ok := errors.AsType[*statusError](err); ok {
		return status.code
	}
	return 0
}
