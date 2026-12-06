package ratelimit

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Policy selects how responses from a host are classified.
type Policy uint8

const (
	// Generic follows RFC 9110 Retry-After and the IETF RateLimit headers,
	// as reverse proxies in front of Gitea, Forgejo and Codeberg send them,
	// and as GitHub's codeload, blob storage and Git hosts may. Its limits
	// are kept per host, because proxies limit by client address.
	Generic Policy = iota
	// GitHub classifies the REST and GraphQL API's primary and secondary
	// rate limits.
	GitHub
	// GitLab classifies GitLab's 429 responses and RateLimit-* headers.
	GitLab
)

// verdict classifies one response.
type verdict struct {
	// limited means the host asked the client to slow down.
	limited bool
	// positive means the host rejected the request before processing it,
	// so even a write can be sent again.
	positive bool
	// wait is the host's requested delay when known; otherwise the
	// transport backs off.
	wait  time.Duration
	known bool
	// resource names the limit; secondary marks a GitHub secondary limit,
	// which applies to every resource of the identity.
	resource  string
	secondary bool
	// transient marks a 502, 503 or 504 that an idempotent GET may retry
	// after a short pause.
	transient bool
}

// usage is the rate-limit state a response reports, used for pacing.
type usage struct {
	resource         string
	remaining, limit int64
	hasLimit         bool
	reset            time.Time
}

// classifier is a provider policy.
type classifier interface {
	// bucket predicts the limit a request counts against before it is sent.
	bucket(req *http.Request) string
	classify(req *http.Request, resp *http.Response, now time.Time) verdict
	usage(resp *http.Response, now time.Time) (usage, bool)
}

func classifierFor(p Policy) classifier {
	switch p {
	case GitHub:
		return githubPolicy{}
	case GitLab:
		return gitlabPolicy{}
	}
	return genericPolicy{}
}

// errorBodyLimit bounds the part of an error body read for classification.
const errorBodyLimit = 64 << 10

// peekBody returns up to limit bytes of resp's body and leaves resp.Body
// reading the whole body from the start. complete reports that the body
// ended within limit.
func peekBody(resp *http.Response, limit int64) (data []byte, complete bool) {
	if resp.Body == nil || resp.Body == http.NoBody {
		return nil, true
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	complete = err == nil && int64(len(data)) <= limit
	original := resp.Body
	resp.Body = readCloser{Reader: io.MultiReader(bytes.NewReader(data), original), Closer: original}
	if int64(len(data)) > limit {
		data = data[:limit]
	}
	return data, complete
}

type readCloser struct {
	io.Reader
	io.Closer
}

func isJSON(resp *http.Response) bool {
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	return mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")
}

// githubPolicy follows GitHub's documentation
// (docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api)
// and the clients that implement it, octokit/plugin-throttling and
// google/go-github.
type githubPolicy struct{}

func (githubPolicy) bucket(req *http.Request) string {
	path := strings.TrimSuffix(req.URL.Path, "/")
	switch {
	case strings.HasSuffix(path, "/graphql"):
		return "graphql"
	case strings.Contains(path, "/search/code"):
		return "code_search"
	case strings.Contains(path, "/search/"):
		return "search"
	}
	return "core"
}

var secondaryText = regexp.MustCompile(`(?i)\bsecondary rate\b|\babuse\b`)

func (p githubPolicy) classify(req *http.Request, resp *http.Response, now time.Time) verdict {
	switch resp.StatusCode {
	case http.StatusForbidden, http.StatusTooManyRequests:
	case http.StatusOK:
		if req.Method == http.MethodPost && p.bucket(req) == "graphql" {
			return p.graphQL(resp, now)
		}
		return verdict{}
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return verdict{transient: true}
	default:
		return verdict{}
	}
	body, _ := peekBody(resp, errorBodyLimit)
	var parsed struct {
		Message          string `json:"message"`
		DocumentationURL string `json:"documentation_url"`
	}
	_ = json.Unmarshal(body, &parsed)
	secondary := secondaryText.MatchString(parsed.Message) ||
		strings.HasSuffix(parsed.DocumentationURL, "secondary-rate-limits") ||
		strings.Contains(parsed.DocumentationURL, "#abuse-rate-limits")
	resource := resp.Header.Get("X-Ratelimit-Resource")
	if resource == "" {
		resource = p.bucket(req)
	}
	exhausted := strings.TrimSpace(resp.Header.Get("X-Ratelimit-Remaining")) == "0"
	if wait, ok := retryAfter(resp.Header, now); ok && wait > 0 {
		// A retry-after header marks a secondary limit, unless the primary
		// limit is also exhausted.
		return verdict{limited: true, positive: true, wait: wait, known: true, resource: resource, secondary: secondary || !exhausted}
	}
	if exhausted {
		v := verdict{limited: true, positive: true, resource: resource}
		if reset, ok := epochHeader(resp.Header, "X-Ratelimit-Reset"); ok {
			// Wait one second past the reset, as octokit does, so the
			// window has rolled over on GitHub's clock too.
			v.wait, v.known = max(reset.Sub(now), 0)+time.Second, true
		}
		return v
	}
	if resp.StatusCode == http.StatusTooManyRequests || secondary {
		return verdict{limited: true, positive: true, resource: resource, secondary: true}
	}
	// Any other 403 is a permission error, never retried.
	return verdict{}
}

// graphQL detects a RATE_LIMITED error, which GitHub returns with HTTP 200.
func (githubPolicy) graphQL(resp *http.Response, now time.Time) verdict {
	body, complete := peekBody(resp, errorBodyLimit)
	if !complete || !bytes.Contains(body, []byte("RATE_LIMITED")) && !secondaryText.Match(body) {
		return verdict{}
	}
	var parsed struct {
		Errors []struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		return verdict{}
	}
	for _, item := range parsed.Errors {
		secondary := secondaryText.MatchString(item.Message)
		if item.Type != "RATE_LIMITED" && !secondary {
			continue
		}
		v := verdict{limited: true, positive: true, resource: "graphql", secondary: secondary}
		if wait, ok := retryAfter(resp.Header, now); ok && wait > 0 {
			v.wait, v.known = wait, true
		} else if reset, ok := epochHeader(resp.Header, "X-Ratelimit-Reset"); ok && !secondary &&
			strings.TrimSpace(resp.Header.Get("X-Ratelimit-Remaining")) == "0" {
			v.wait, v.known = max(reset.Sub(now), 0)+time.Second, true
		} else if !secondary {
			// Without usable headers treat it like a secondary limit.
			v.secondary = true
		}
		return v
	}
	return verdict{}
}

func (githubPolicy) usage(resp *http.Response, _ time.Time) (usage, bool) {
	remaining, ok := headerInt(resp.Header, "X-Ratelimit-Remaining")
	if !ok {
		return usage{}, false
	}
	u := usage{resource: resp.Header.Get("X-Ratelimit-Resource"), remaining: remaining}
	u.limit, u.hasLimit = headerInt(resp.Header, "X-Ratelimit-Limit")
	u.reset, _ = epochHeader(resp.Header, "X-Ratelimit-Reset")
	if !u.reset.IsZero() {
		u.reset = u.reset.Add(time.Second)
	}
	return u, true
}

// gitlabPolicy follows docs.gitlab.com/user/gitlab_com/rate_limits and
// gitlab-org/api/client-go: wait for Retry-After, then RateLimit-Reset, then
// back off. A 403 is never treated as a rate limit.
type gitlabPolicy struct{}

func (gitlabPolicy) bucket(*http.Request) string { return "api" }

func (gitlabPolicy) classify(_ *http.Request, resp *http.Response, now time.Time) verdict {
	switch resp.StatusCode {
	case http.StatusTooManyRequests:
		v := verdict{limited: true, positive: true, resource: resp.Header.Get("RateLimit-Name")}
		if wait, ok := retryAfter(resp.Header, now); ok {
			v.wait, v.known = wait, true
		} else if reset, ok := epochHeader(resp.Header, "RateLimit-Reset"); ok {
			v.wait, v.known = max(reset.Sub(now), 0), true
		}
		return v
	case http.StatusServiceUnavailable:
		if wait, ok := retryAfter(resp.Header, now); ok {
			return verdict{limited: true, positive: true, wait: wait, known: true}
		}
		return verdict{transient: true}
	case http.StatusBadGateway, http.StatusGatewayTimeout:
		return verdict{transient: true}
	}
	return verdict{}
}

func (gitlabPolicy) usage(resp *http.Response, _ time.Time) (usage, bool) {
	remaining, ok := headerInt(resp.Header, "RateLimit-Remaining")
	if !ok {
		return usage{}, false
	}
	// RateLimit-Limit is rescaled to a minute while RateLimit-Remaining is
	// not, so only Remaining and Reset are used.
	u := usage{resource: resp.Header.Get("RateLimit-Name"), remaining: remaining}
	u.reset, _ = epochHeader(resp.Header, "RateLimit-Reset")
	return u, true
}

// genericPolicy handles reverse-proxy limits: Traefik, Caddy, nginx,
// HAProxy and Cloudflare in front of Gitea and Forgejo (Codeberg), and
// Gitea's own QoS load shedding.
type genericPolicy struct{}

func (genericPolicy) bucket(*http.Request) string { return "" }

func (genericPolicy) classify(_ *http.Request, resp *http.Response, now time.Time) verdict {
	status := resp.StatusCode
	switch status {
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
	case http.StatusBadGateway, http.StatusGatewayTimeout:
		return verdict{transient: true}
	default:
		return verdict{}
	}
	body, _ := peekBody(resp, errorBodyLimit)
	if !isJSON(resp) && bytes.Contains(bytes.ToLower(body), []byte("blocked")) {
		// Codeberg's "Your IP address has been blocked" is a block, not
		// throttling: waiting does not help, so it is reported at once.
		return verdict{}
	}
	wait, hasRetryAfter := retryAfter(resp.Header, now)
	// A 429, a 503 with Retry-After, or Gitea's QoS 503 ("Service
	// Unavailable" with no Retry-After) is rejected before the request is
	// handled. Other 503s may come from an outage after a write was applied.
	qos := status == http.StatusServiceUnavailable && strings.TrimSpace(string(body)) == "Service Unavailable"
	v := verdict{limited: true, positive: status == http.StatusTooManyRequests || hasRetryAfter || qos}
	if hasRetryAfter {
		v.wait, v.known = wait, true
	} else if limit, ok := parseIETF(resp.Header); ok && limit.remaining == 0 && limit.reset > 0 {
		v.wait, v.known, v.resource = limit.reset, true, limit.name
	}
	return v
}

func (genericPolicy) usage(resp *http.Response, now time.Time) (usage, bool) {
	limit, ok := parseIETF(resp.Header)
	if !ok {
		return usage{}, false
	}
	u := usage{resource: limit.name, remaining: limit.remaining, limit: limit.quota, hasLimit: limit.hasQuota}
	if limit.reset > 0 {
		u.reset = now.Add(limit.reset)
	}
	return u, true
}
