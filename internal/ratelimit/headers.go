package ratelimit

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

// retryAfter parses an RFC 9110 Retry-After header: delay-seconds or an
// HTTP-date. ok is false when the header is absent, blank or malformed.
func retryAfter(header http.Header, now time.Time) (time.Duration, bool) {
	value := strings.TrimSpace(header.Get("Retry-After"))
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		if seconds < 0 {
			return 0, false
		}
		return time.Duration(min(seconds, maxHeaderSeconds)) * time.Second, true
	}
	at, err := http.ParseTime(value)
	if err != nil {
		return 0, false
	}
	return max(at.Sub(now), 0), true
}

// maxHeaderSeconds bounds header values so durations cannot overflow.
const maxHeaderSeconds = 30 * 24 * 3600

// headerInt parses a nonnegative integer header.
func headerInt(header http.Header, name string) (int64, bool) {
	value, err := strconv.ParseInt(strings.TrimSpace(header.Get(name)), 10, 64)
	if err != nil || value < 0 {
		return 0, false
	}
	return value, true
}

// epochHeader parses a header holding Unix seconds, such as GitHub's
// x-ratelimit-reset or GitLab's RateLimit-Reset.
func epochHeader(header http.Header, name string) (time.Time, bool) {
	value, ok := headerInt(header, name)
	if !ok || value == 0 {
		return time.Time{}, false
	}
	return time.Unix(value, 0), true
}

// ietfLimit is one item of the IETF RateLimit header
// (draft-ietf-httpapi-ratelimit-headers), for example
// `"baseline";r=1990;t=600`, with the quota q from RateLimit-Policy.
type ietfLimit struct {
	name             string
	remaining, quota int64
	reset            time.Duration
	hasQuota         bool
}

// parseIETF reads the RateLimit and RateLimit-Policy headers. Of several
// limits it returns the one with the fewest remaining requests.
func parseIETF(header http.Header) (ietfLimit, bool) {
	var best ietfLimit
	found := false
	for _, item := range structuredItems(header.Values("RateLimit")) {
		r, okR := item.params["r"]
		if !okR {
			continue
		}
		limit := ietfLimit{name: item.name, remaining: r}
		if t, ok := item.params["t"]; ok {
			limit.reset = time.Duration(min(t, maxHeaderSeconds)) * time.Second
		}
		if !found || limit.remaining < best.remaining {
			best, found = limit, true
		}
	}
	if !found {
		return best, false
	}
	for _, item := range structuredItems(header.Values("RateLimit-Policy")) {
		if item.name == best.name {
			if q, ok := item.params["q"]; ok {
				best.quota, best.hasQuota = q, true
			}
			if w, ok := item.params["w"]; ok && best.reset == 0 {
				best.reset = time.Duration(min(w, maxHeaderSeconds)) * time.Second
			}
		}
	}
	return best, true
}

type structuredItem struct {
	name   string
	params map[string]int64
}

// structuredItems parses a structured-field list of tokens or strings with
// integer parameters, enough for the RateLimit headers.
func structuredItems(values []string) []structuredItem {
	var items []structuredItem
	for _, value := range values {
		for member := range strings.SplitSeq(value, ",") {
			parts := strings.Split(member, ";")
			name := strings.Trim(strings.TrimSpace(parts[0]), `"`)
			item := structuredItem{name: name, params: map[string]int64{}}
			for _, param := range parts[1:] {
				key, raw, ok := strings.Cut(strings.TrimSpace(param), "=")
				if !ok {
					continue
				}
				if n, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); err == nil && n >= 0 {
					item.params[strings.ToLower(key)] = n
				}
			}
			items = append(items, item)
		}
	}
	return items
}
