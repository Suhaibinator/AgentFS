// Package ratelimit makes AgentFS a well-behaved API client. Its
// http.RoundTripper waits out the rate limits GitHub, GitLab and the proxies
// in front of Gitea and Forgejo announce, shares what it learns across every
// client in the process, and reports a limit it cannot wait out as
// *scm.RateLimitError without contacting the host again.
package ratelimit

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
)

// Options configure one wrapped client.
type Options struct {
	Policy Policy
	// Provider names the service in errors, such as "GitHub". The default
	// is GitHub or GitLab for those policies and the host otherwise.
	Provider string
	// Identity names the credential, such as "installation:42", when the
	// transport cannot see it in the request because an inner transport
	// adds it. By default it is a keyed hash of the Authorization and
	// Private-Token headers. The Generic policy keys limits per host and
	// ignores it.
	Identity string
	// Bucket overrides the policy's bucket, for example "git" for Git
	// smart HTTP on a GitLab host.
	Bucket string
	// FailFast returns *scm.RateLimitError instead of waiting or retrying,
	// for downloads from signed redirect URLs that expire: the caller asks
	// the API for a fresh URL after the wait (see Retry).
	FailFast bool
}

// Wrapped is implemented by transports that already apply rate limiting
// further in, so Wrap leaves them alone.
type Wrapped interface {
	RateLimited()
}

// Transport applies the rate-limit policy to requests sent through Next.
type Transport struct {
	next    http.RoundTripper
	options Options
	policy  classifier
}

// RateLimited implements Wrapped.
func (*Transport) RateLimited() {}

// Wrap returns a copy of client, or of http.DefaultClient when it is nil,
// whose transport applies options. It never modifies client. A client whose
// transport is already rate limited is returned as it is.
func Wrap(client *http.Client, options Options) *http.Client {
	if client == nil {
		client = http.DefaultClient
	}
	configured := *client
	if _, ok := configured.Transport.(Wrapped); ok {
		return &configured
	}
	next := configured.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	configured.Transport = &Transport{next: next, options: options, policy: classifierFor(options.Policy)}
	return &configured
}

// IsWrapped reports whether client already applies rate limiting.
func IsWrapped(client *http.Client) bool {
	if client == nil {
		return false
	}
	_, ok := client.Transport.(Wrapped)
	return ok
}

var salt = func() []byte {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return b
}()

// fingerprint identifies a credential without retaining it.
func fingerprint(credential string) string {
	mac := hmac.New(sha256.New, salt)
	mac.Write([]byte(credential))
	return hex.EncodeToString(mac.Sum(nil)[:12])
}

func (t *Transport) key(req *http.Request) (identity, bucket key) {
	origin := strings.ToLower(req.URL.Scheme + "://" + req.URL.Host)
	id := ""
	if t.options.Policy != Generic {
		id = t.options.Identity
		if id == "" {
			credential := req.Header.Get("Authorization") + "\x00" + req.Header.Get("Private-Token")
			id = "anonymous"
			if credential != "\x00" {
				id = fingerprint(credential)
			}
		}
	}
	b := t.options.Bucket
	if b == "" {
		b = t.policy.bucket(req)
	}
	return key{origin: origin, identity: id}, key{origin: origin, identity: id, bucket: b}
}

func (t *Transport) provider(req *http.Request) string {
	switch {
	case t.options.Provider != "":
		return t.options.Provider
	case t.options.Policy == GitHub:
		return "GitHub"
	case t.options.Policy == GitLab:
		return "GitLab"
	}
	return req.URL.Hostname()
}

// isWrite reports whether req may change state upstream. A GitHub GraphQL
// POST is a write only when it is a mutation.
func (t *Transport) isWrite(req *http.Request) bool {
	switch req.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	if t.options.Policy == GitHub && req.Method == http.MethodPost && t.policy.bucket(req) == "graphql" && req.GetBody != nil {
		if body, err := req.GetBody(); err == nil {
			defer body.Close()
			var payload struct {
				Query string `json:"query"`
			}
			if json.NewDecoder(io.LimitReader(body, 1<<20)).Decode(&payload) == nil {
				return isMutation(payload.Query)
			}
		}
	}
	return true
}

func isMutation(query string) bool {
	for {
		query = strings.TrimLeft(query, " \t\r\n,\ufeff")
		if !strings.HasPrefix(query, "#") {
			break
		}
		_, query, _ = strings.Cut(query, "\n")
	}
	return strings.HasPrefix(query, "mutation") || strings.HasPrefix(query, "subscription")
}

// RoundTrip implements http.RoundTripper.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	reg := registryFrom(ctx)
	limits := reg.limits(t.options.Policy)
	identityKey, bucketKey := t.key(req)
	identity := reg.acquire(identityKey, limits.Concurrency)
	bucket := identity
	if bucketKey != identityKey {
		bucket = reg.acquire(bucketKey, limits.Concurrency)
	}
	held := true
	defer func() {
		if held {
			t.releaseEntries(reg, identity, bucket)
		}
	}()
	closeBody := func() {
		if req.Body != nil {
			req.Body.Close()
		}
	}
	write := t.isWrite(req)
	idempotent := req.Method == http.MethodGet || req.Method == http.MethodHead
	rewindable := req.Body == nil || req.Body == http.NoBody || req.GetBody != nil
	retries, transientRetries := 0, 0

	for attempt := 0; ; attempt++ {
		if err := t.waitUnblocked(ctx, reg, identity, bucket); err != nil {
			if attempt == 0 {
				closeBody()
			}
			return nil, err
		}
		if !t.options.FailFast {
			t.pace(ctx, reg, limits, bucket)
		}
		send := req
		if attempt > 0 {
			send = req.Clone(ctx)
			if req.GetBody != nil && req.Body != nil && req.Body != http.NoBody {
				body, err := req.GetBody()
				if err != nil {
					return nil, err
				}
				send.Body = body
			}
		}
		sent, release, err := t.admit(ctx, reg, limits, identity, write)
		if err != nil {
			if attempt == 0 {
				closeBody()
			}
			return nil, err
		}
		reg.mu.Lock()
		bucket.lastStart = reg.Now()
		reg.mu.Unlock()
		resp, err := t.next.RoundTrip(send)
		sent()
		if err != nil {
			release()
			return nil, err
		}
		now := reg.Now()
		v := t.policy.classify(req, resp, now)
		t.observe(reg, identity, bucket, req, resp, now, v.limited && v.positive)

		switch {
		case v.limited && v.positive:
			limit := t.block(reg, limits, identity, bucket, req, resp, v, now)
			allowed := limits.Retries
			if write {
				allowed = limits.WriteRetries
			}
			if t.options.FailFast || retries >= allowed || !rewindable {
				discard(resp)
				release()
				return nil, t.giveUp(ctx, limit)
			}
			retries++
			discard(resp)
			release()
			// The next iteration waits for the block to pass, or fails
			// at once if it does not fit before the deadline.
			continue
		case (v.limited || v.transient) && idempotent && !t.options.FailFast:
			budget := limits.TransientRetries
			base := limits.TransientBackoff
			if v.limited {
				// A 503 from a proxy without Retry-After: back off as for
				// a rate limit, but the request may have reached the host.
				budget, base = limits.Retries, limits.Backoff
			}
			if transientRetries >= budget {
				break
			}
			wait := v.wait
			if !v.known {
				wait = backoff(reg, limits, base, transientRetries)
			}
			if !reg.fits(ctx, wait) {
				break
			}
			transientRetries++
			discard(resp)
			release()
			if err := reg.Sleep(ctx, wait); err != nil {
				return nil, err
			}
			continue
		}
		held = false
		resp.Body = &releasingBody{ReadCloser: resp.Body, release: func() {
			release()
			t.releaseEntries(reg, identity, bucket)
		}}
		return resp, nil
	}
}

func (t *Transport) releaseEntries(reg *Registry, identity, bucket *entry) {
	reg.release(identity)
	if bucket != identity {
		reg.release(bucket)
	}
}

// waitUnblocked waits until neither the credential nor the bucket is
// blocked. A wait that does not fit fails with the limit that set it,
// without contacting the host.
func (t *Transport) waitUnblocked(ctx context.Context, reg *Registry, identity, bucket *entry) error {
	for {
		reg.mu.Lock()
		now := reg.Now()
		until, limit := bucket.blockedUntil, bucket.limit
		if identity.blockedUntil.After(until) {
			until, limit = identity.blockedUntil, identity.limit
		}
		reg.mu.Unlock()
		wait := until.Sub(now)
		if wait <= 0 {
			return nil
		}
		if t.options.FailFast || !reg.fits(ctx, wait) {
			return t.giveUp(ctx, &limit)
		}
		if err := reg.Sleep(ctx, wait); err != nil {
			return err
		}
	}
}

func (t *Transport) giveUp(ctx context.Context, limit *scm.RateLimitError) error {
	err := *limit
	if !t.options.FailFast {
		scm.ReportRateLimit(ctx, &err)
	}
	return &err
}

// pace spreads requests when a bucket's remaining requests run low: the
// next request waits for its share of the time to the reset, at most
// MaxPace, and only when that fits the deadline. Pacing never fails a
// request.
func (t *Transport) pace(ctx context.Context, reg *Registry, limits Limits, bucket *entry) {
	if limits.MaxPace <= 0 {
		return
	}
	reg.mu.Lock()
	u, ok, last := bucket.usage, bucket.hasUsage, bucket.lastStart
	now := reg.Now()
	reg.mu.Unlock()
	if !ok || u.reset.IsZero() || !u.reset.After(now) {
		return
	}
	low := int64(10)
	if u.hasLimit && u.limit/10 > low {
		low = u.limit / 10
	}
	if u.remaining >= low {
		return
	}
	interval := u.reset.Sub(now) / time.Duration(u.remaining+1)
	wait := min(last.Add(interval).Sub(now), limits.MaxPace)
	if wait > 0 && reg.fits(ctx, wait) {
		_ = reg.Sleep(ctx, wait)
	}
}

// admit takes a concurrency slot and, for a write when the policy paces
// writes, the write lock, waiting out the gap after the previous write.
// sent releases the write lock once the response headers arrive; release
// returns the slot.
func (t *Transport) admit(ctx context.Context, reg *Registry, limits Limits, identity *entry, write bool) (sent, release func(), err error) {
	paced := write && limits.WriteGap > 0
	unlock := func() {}
	if paced {
		select {
		case identity.write <- struct{}{}:
		case <-ctx.Done():
			return nil, nil, context.Cause(ctx)
		}
		var once sync.Once
		unlock = func() {
			once.Do(func() {
				reg.mu.Lock()
				identity.lastWrite = reg.Now()
				reg.mu.Unlock()
				<-identity.write
			})
		}
		reg.mu.Lock()
		last := identity.lastWrite
		wait := last.Add(limits.WriteGap).Sub(reg.Now())
		reg.mu.Unlock()
		if !last.IsZero() && wait > 0 {
			if err := reg.Sleep(ctx, wait); err != nil {
				<-identity.write
				return nil, nil, err
			}
		}
	}
	select {
	case identity.slots <- struct{}{}:
	case <-ctx.Done():
		if paced {
			<-identity.write
		}
		return nil, nil, context.Cause(ctx)
	}
	var once sync.Once
	return unlock, func() {
		unlock()
		once.Do(func() { <-identity.slots })
	}, nil
}

// observe records the usage a response reports, for pacing, and resets
// the backoff after a response that was not limited. A response that
// reports no requests left blocks the bucket until the reset, so the next
// request does not have to be rejected first.
func (t *Transport) observe(reg *Registry, identity, bucket *entry, req *http.Request, resp *http.Response, now time.Time, limited bool) {
	u, ok := t.policy.usage(resp, now)
	reg.mu.Lock()
	defer reg.mu.Unlock()
	if limited {
		// The block set from the response governs the next request.
		return
	}
	bucket.strikes, identity.strikes = 0, 0
	if !ok {
		return
	}
	bucket.usage, bucket.hasUsage = u, true
	if u.remaining == 0 && u.reset.After(now) && u.reset.After(bucket.blockedUntil) {
		bucket.blockedUntil = u.reset
		bucket.limit = scm.RateLimitError{
			Provider: t.provider(req), Host: req.URL.Host, Resource: u.resource, Status: resp.StatusCode, RetryAt: u.reset,
		}
	}
}

// block records a rate-limit response: the bucket, or the whole credential
// for a GitHub secondary limit, is blocked until the wait has passed.
func (t *Transport) block(reg *Registry, limits Limits, identity, bucket *entry, req *http.Request, resp *http.Response, v verdict, now time.Time) *scm.RateLimitError {
	reg.mu.Lock()
	defer reg.mu.Unlock()
	target := bucket
	if v.secondary {
		target = identity
	}
	wait := v.wait
	if !v.known {
		wait = backoff(reg, limits, limits.Backoff, target.strikes)
	}
	target.strikes++
	until := now.Add(wait)
	limit := scm.RateLimitError{
		Provider: t.provider(req), Host: req.URL.Host, Resource: v.resource, Secondary: v.secondary,
		Status: resp.StatusCode, RetryAt: until,
	}
	if until.After(target.blockedUntil) {
		target.blockedUntil = until
		target.limit = limit
	}
	return &limit
}

// backoff returns the n-th exponential backoff from base, capped at
// MaxBackoff, with full jitter unless the policy disables it. A GitHub
// secondary limit without retry-after waits at least a minute.
func backoff(reg *Registry, limits Limits, base time.Duration, n int) time.Duration {
	d := base
	for range min(n, 16) {
		d *= 2
	}
	d = min(d, max(limits.MaxBackoff, base))
	if limits.NoJitter {
		return d
	}
	return reg.jitter(d)
}

// discard drains a little of a response body so the connection can be
// reused, then closes it.
func discard(resp *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, errorBodyLimit))
	resp.Body.Close()
}

// releasingBody returns the request's concurrency slot when the body is
// closed or read to the end.
type releasingBody struct {
	io.ReadCloser
	release func()
	once    sync.Once
}

func (b *releasingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		b.once.Do(b.release)
	}
	return n, err
}

func (b *releasingBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.release)
	return err
}

// Retry runs attempt until it does not fail with *scm.RateLimitError. Each
// time it does, Retry waits until the limit's RetryAt when that fits in
// ctx's deadline and tries again, at most three times; otherwise it returns
// the error. Use it around a request for a signed redirect URL and the
// FailFast download that follows, so that a wait never reuses an expired
// URL.
func Retry(ctx context.Context, attempt func() error) error {
	reg := registryFrom(ctx)
	for n := 0; ; n++ {
		err := attempt()
		limit, ok := errors.AsType[*scm.RateLimitError](err)
		if !ok {
			return err
		}
		if ctx.Err() != nil {
			return limit
		}
		wait := limit.RetryAt.Sub(reg.Now())
		if n >= 3 || !reg.fits(ctx, wait) {
			scm.ReportRateLimit(ctx, limit)
			return limit
		}
		if err := reg.Sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// AsError returns the *scm.RateLimitError in err's chain, if any. Use it to
// report a rate limit without the request URL an *url.Error adds.
func AsError(err error) (*scm.RateLimitError, bool) {
	return errors.AsType[*scm.RateLimitError](err)
}
