package ratelimit

import (
	"context"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
)

// Limits tunes one policy. Zero fields select the policy's defaults.
type Limits struct {
	// Concurrency caps in-flight requests per host and credential.
	Concurrency int
	// WriteGap is the least time between the end of one write and the
	// start of the next for the same host and credential; writes are
	// serialized when it is set.
	WriteGap time.Duration
	// Retries bounds the retries of one request after rate-limit
	// responses; WriteRetries bounds them for writes.
	Retries, WriteRetries int
	// TransientRetries bounds retries of an idempotent GET after a 502,
	// 503 or 504.
	TransientRetries int
	// Backoff is the first wait after a rate-limit response that names no
	// time; it doubles on each retry up to MaxBackoff. Jitter randomizes it
	// unless NoJitter is set.
	Backoff, MaxBackoff time.Duration
	NoJitter            bool
	// TransientBackoff is the first wait after a 502, 503 or 504.
	TransientBackoff time.Duration
	// MaxPace is the longest delay pacing adds to one request when a
	// limit's remaining requests run low.
	MaxPace time.Duration
}

var defaultLimits = map[Policy]Limits{
	// GitHub: octokit's 10 concurrent requests and one second between
	// writes; secondary limits without retry-after wait 60 s and double.
	GitHub: {Concurrency: 10, WriteGap: time.Second, Retries: 3, WriteRetries: 1, TransientRetries: 2,
		Backoff: time.Minute, MaxBackoff: 4 * time.Minute, NoJitter: true, TransientBackoff: 500 * time.Millisecond, MaxPace: time.Second},
	// GitLab: client-go retries 429 five times; backoff from 1 s to 60 s.
	GitLab: {Concurrency: 8, Retries: 5, WriteRetries: 5, TransientRetries: 2,
		Backoff: time.Second, MaxBackoff: time.Minute, TransientBackoff: 500 * time.Millisecond, MaxPace: time.Second},
	// Gitea and proxies: four concurrent requests per host, full-jitter
	// backoff from 1 s to 60 s, four retries.
	Generic: {Concurrency: 4, Retries: 4, WriteRetries: 4, TransientRetries: 2,
		Backoff: time.Second, MaxBackoff: time.Minute, TransientBackoff: 500 * time.Millisecond, MaxPace: time.Second},
}

// Registry holds the limiter state shared by every transport that uses it.
// The zero value is not usable; use NewRegistry. Fields may be set before
// the registry is first used.
type Registry struct {
	// Now, Sleep and Jitter make waits testable. Jitter returns a random
	// duration in [0, d].
	Now    func() time.Time
	Sleep  func(ctx context.Context, d time.Duration) error
	Jitter func(d time.Duration) time.Duration
	// MaxWait is the longest single wait a request makes before it fails
	// with *scm.RateLimitError instead. Margin is kept free before the
	// context's deadline for the retried request itself.
	MaxWait, Margin time.Duration
	// IdleTTL and MaxKeys bound the state: an unused key with no active
	// limit is dropped after IdleTTL, or sooner when there are more than
	// MaxKeys keys.
	IdleTTL time.Duration
	MaxKeys int
	// Limits overrides the per-policy defaults: a positive field replaces
	// the default, and a negative WriteGap, retry count or MaxPace turns
	// that behaviour off.
	Limits map[Policy]Limits

	mu        sync.Mutex
	entries   map[key]*entry
	lastSweep time.Time
}

// NewRegistry returns a registry that uses the real clock.
func NewRegistry() *Registry {
	return &Registry{
		Now: time.Now, Sleep: sleep, Jitter: func(d time.Duration) time.Duration {
			if d <= 0 {
				return 0
			}
			return rand.N(d + 1)
		},
		MaxWait: time.Minute, Margin: 2 * time.Second, IdleTTL: 10 * time.Minute, MaxKeys: 1024,
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// Default is the registry shared by every provider in the process, so
// sessions using the same credentials see each other's limits.
var Default = NewRegistry()

type registryKey struct{}

// WithRegistry returns a context whose requests use r instead of Default.
func WithRegistry(ctx context.Context, r *Registry) context.Context {
	return context.WithValue(ctx, registryKey{}, r)
}

func registryFrom(ctx context.Context) *Registry {
	if r, ok := ctx.Value(registryKey{}).(*Registry); ok && r != nil {
		return r
	}
	return Default
}

func (r *Registry) limits(p Policy) Limits {
	l := defaultLimits[p]
	if custom, ok := r.Limits[p]; ok {
		if custom.Concurrency > 0 {
			l.Concurrency = custom.Concurrency
		}
		if custom.WriteGap != 0 {
			l.WriteGap = max(custom.WriteGap, 0)
		}
		if custom.Retries != 0 {
			l.Retries = max(custom.Retries, 0)
		}
		if custom.WriteRetries != 0 {
			l.WriteRetries = max(custom.WriteRetries, 0)
		}
		if custom.TransientRetries != 0 {
			l.TransientRetries = max(custom.TransientRetries, 0)
		}
		if custom.Backoff > 0 {
			l.Backoff = custom.Backoff
		}
		if custom.MaxBackoff > 0 {
			l.MaxBackoff = custom.MaxBackoff
		}
		if custom.TransientBackoff > 0 {
			l.TransientBackoff = custom.TransientBackoff
		}
		if custom.MaxPace != 0 {
			l.MaxPace = max(custom.MaxPace, 0)
		}
		l.NoJitter = l.NoJitter || custom.NoJitter
	}
	return l
}

type waitDeadlineKey struct{}

type waitDeadlines struct {
	command, script time.Time
}

// WithCommandTimeout gives a shell utility a local timer. A rate-limit wait
// that fits the script can run until this timer expires. An earlier deadline
// imposed by the HTTP client still governs whether the wait can start.
func WithCommandTimeout(parent context.Context, duration time.Duration, cause error) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeoutCause(parent, duration, cause)
	command, _ := ctx.Deadline()
	script, ok := waitDeadline(parent)
	if ok && command.Before(script) {
		ctx = context.WithValue(ctx, waitDeadlineKey{}, waitDeadlines{command, script})
	}
	return ctx, cancel
}

func waitDeadline(ctx context.Context) (time.Time, bool) {
	deadline, ok := ctx.Deadline()
	if limits, timed := ctx.Value(waitDeadlineKey{}).(waitDeadlines); timed && deadline.Equal(limits.command) {
		return limits.script, true
	}
	return deadline, ok
}

// fits reports whether a wait of d can be made without passing MaxWait or
// coming within Margin of the applicable request deadline.
func (r *Registry) fits(ctx context.Context, d time.Duration) bool {
	if d > r.MaxWait {
		return false
	}
	if deadline, ok := waitDeadline(ctx); ok && time.Until(deadline)-r.Margin < d {
		return false
	}
	return true
}

func (r *Registry) jitter(d time.Duration) time.Duration {
	return min(max(r.Jitter(d), 0), d)
}

// key identifies one limit: an origin (scheme, host and port), a credential
// fingerprint, and a bucket such as GitHub's "core" or "graphql". The entry
// with an empty bucket holds what applies to the whole credential: the
// concurrency cap, write pacing and secondary limits.
type key struct {
	origin, identity, bucket string
}

type entry struct {
	// Guarded by Registry.mu.
	refs     int
	lastUsed time.Time
	// blockedUntil is when requests may be sent again; limit describes the
	// response that set it.
	blockedUntil time.Time
	limit        scm.RateLimitError
	// strikes counts consecutive rate-limit responses, for backoff.
	strikes int
	// Pacing state.
	usage     usage
	hasUsage  bool
	lastStart time.Time
	lastWrite time.Time

	// slots caps concurrency; write serializes writes. Neither is
	// guarded by mu.
	slots chan struct{}
	write chan struct{}
}

// acquire returns the entry for k, creating it, and holds a reference that
// keeps it from eviction until release.
func (r *Registry) acquire(k key, concurrency int) *entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.entries == nil {
		r.entries = make(map[key]*entry)
	}
	now := r.Now()
	r.sweep(now)
	e, ok := r.entries[k]
	if !ok {
		e = &entry{slots: make(chan struct{}, max(concurrency, 1)), write: make(chan struct{}, 1)}
		r.entries[k] = e
	}
	e.refs++
	e.lastUsed = now
	return e
}

func (r *Registry) release(e *entry) {
	r.mu.Lock()
	e.refs--
	e.lastUsed = r.Now()
	r.mu.Unlock()
}

// sweep drops idle entries. It runs at most once per minute unless the
// registry holds more than MaxKeys entries. An entry that is in use or
// still blocks requests is kept, so eviction never lifts a limit early.
func (r *Registry) sweep(now time.Time) {
	if len(r.entries) <= r.MaxKeys && now.Sub(r.lastSweep) < time.Minute {
		return
	}
	r.lastSweep = now
	for k, e := range r.entries {
		if e.refs == 0 && !e.blockedUntil.After(now) && now.Sub(e.lastUsed) >= r.IdleTTL {
			delete(r.entries, k)
		}
	}
	if len(r.entries) <= r.MaxKeys {
		return
	}
	// Over the cap: drop the least recently used idle entries.
	for len(r.entries) > r.MaxKeys {
		var oldest key
		var found *entry
		for k, e := range r.entries {
			if e.refs == 0 && !e.blockedUntil.After(now) && (found == nil || e.lastUsed.Before(found.lastUsed)) {
				oldest, found = k, e
			}
		}
		if found == nil {
			return
		}
		delete(r.entries, oldest)
	}
}

// Len returns the number of keys held, for tests.
func (r *Registry) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.entries)
}
