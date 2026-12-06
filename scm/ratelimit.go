package scm

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrRateLimited matches a *RateLimitError with errors.Is.
var ErrRateLimited = errors.New("rate limited")

// RateLimitError reports that an upstream host asked AgentFS to slow down
// and the wait did not fit in the request's deadline. The provider adapters
// wait out shorter limits themselves, so callers only see limits they would
// have to wait for. No request was processed upstream: the error is only
// returned when the host rejected the request or AgentFS held it back, so
// the operation can be repeated once RetryAt has passed.
type RateLimitError struct {
	// Provider names the service, such as "GitHub", "GitLab" or a host name.
	Provider string
	// Host is the upstream host and port that limited the request.
	Host string
	// Resource is the limit's name when the host reports one, such as
	// GitHub's x-ratelimit-resource ("core", "search", "graphql") or
	// GitLab's RateLimit-Name.
	Resource string
	// Secondary marks a GitHub secondary (abuse) rate limit.
	Secondary bool
	// Status is the HTTP status of the response that set the limit, such as
	// 403, 429 or 503. It is 200 for a GitHub GraphQL RATE_LIMITED error, or
	// when a successful response reported that no requests remain.
	Status int
	// RetryAt is the earliest time to repeat the request.
	RetryAt time.Time
}

func (e *RateLimitError) Error() string {
	var b strings.Builder
	b.WriteString(e.Provider)
	switch {
	case e.Secondary:
		b.WriteString(" secondary rate limit")
	case e.Status == 503:
		b.WriteString(" is overloaded (HTTP 503)")
	case e.Provider == "GitHub" || e.Provider == "GitLab":
		b.WriteString(" API rate limit")
	default:
		b.WriteString(" rate limit")
	}
	if e.Resource != "" {
		fmt.Fprintf(&b, " (%s)", e.Resource)
	}
	if e.Status != 503 {
		b.WriteString(" reached")
	}
	if !e.RetryAt.IsZero() {
		at := e.RetryAt.UTC()
		layout := "15:04:05 UTC"
		if d := time.Until(at); d > 12*time.Hour || d < -12*time.Hour {
			layout = "2006-01-02 15:04:05 UTC"
		}
		verb := "retry after "
		if !e.Secondary && e.Status != 503 && (e.Provider == "GitHub" || e.Provider == "GitLab") {
			verb = "resets at "
		}
		b.WriteString("; " + verb + at.Format(layout))
	}
	return b.String()
}

// Is reports whether target is ErrRateLimited.
func (e *RateLimitError) Is(target error) bool { return target == ErrRateLimited }

type rateLimitHandlerKey struct{}

// WithRateLimitHandler returns a context whose provider requests call handle
// when they give up on a rate limit, before the *RateLimitError reaches the
// caller. The shell uses it to stop a whole script, so that the host can
// repeat the invocation later instead of the agent seeing partial output.
func WithRateLimitHandler(ctx context.Context, handle func(*RateLimitError)) context.Context {
	return context.WithValue(ctx, rateLimitHandlerKey{}, handle)
}

// ReportRateLimit calls the handler installed by WithRateLimitHandler, if
// any. Provider adapters call it when they return err.
func ReportRateLimit(ctx context.Context, err *RateLimitError) {
	if handle, ok := ctx.Value(rateLimitHandlerKey{}).(func(*RateLimitError)); ok && err != nil {
		handle(err)
	}
}
