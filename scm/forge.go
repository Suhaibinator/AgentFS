package scm

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"sync"
	"time"
)

// Forge is an optional Provider capability for hosts that offer code review,
// issue tracking and CI on top of Git hosting, such as GitHub. The gh command
// uses it for the repository of a mount whose provider implements it, or that
// a wrapper exposes through ForgeProvider.
//
// Forge holds the operations every gh invocation needs. The domain interfaces
// below (PullRequestReader, PullRequestWriter, IssueTracker, Commenter,
// RunReader and APIReader) are optional so an implementation can add them one
// at a time. Each method enforces its caller's credentials. Callers authorize
// the repository before calling a method; implementations must never send a
// request to a host other than their configured API endpoint.
//
// Repository names are "owner/name". Struct fields with json tags use the
// field names and shapes of GitHub CLI's --json output, so the gh command can
// export them without a translation table.
type Forge interface {
	// ForgeHost is the web host that names repositories in URLs and in
	// HOST/OWNER/REPO selectors, for example "github.com".
	ForgeHost() string
	// Viewer is the account whose credentials the provider uses.
	Viewer(ctx context.Context) (Actor, error)
	// AuthStatus describes the provider's authentication without revealing
	// any credential.
	AuthStatus(ctx context.Context) (AuthStatus, error)
	// Repository returns repository metadata. Fields lists the requested gh
	// --json fields; an empty list requests the fields gh repo view prints.
	Repository(ctx context.Context, repo string, fields []string) (*Repository, error)
}

// ForgeProvider is implemented by Provider wrappers, such as caches, that
// expose the Forge of the provider they wrap.
type ForgeProvider interface {
	Forge() (Forge, bool)
}

// AsForge returns the Forge capability of p, looking through wrappers that
// implement ForgeProvider.
func AsForge(p Provider) (Forge, bool) {
	if p == nil {
		return nil, false
	}
	if forge, ok := p.(Forge); ok {
		return forge, true
	}
	if wrapper, ok := p.(ForgeProvider); ok {
		return wrapper.Forge()
	}
	return nil, false
}

// ErrAlreadyExists reports that a create request conflicts with an existing
// object, such as an open pull request for the same head and base.
var ErrAlreadyExists = errors.New("already exists")

// ErrNotImplemented reports a Forge operation that this provider version
// does not implement yet.
var ErrNotImplemented = errors.New("not implemented")

// Actor is a user, bot or app. JSON follows gh's author shape.
type Actor struct {
	ID    string `json:"id,omitempty"`
	Login string `json:"login"`
	Name  string `json:"name,omitempty"`
	IsBot bool   `json:"is_bot,omitempty"`
	// DatabaseID is the numeric REST ID, when known.
	DatabaseID int64 `json:"databaseId,omitempty"`
	// Type is the GraphQL __typename or REST type, such as User, Bot or Team.
	Type string `json:"-"`
}

// AuthStatus is a credential-free description of how a provider signs in.
type AuthStatus struct {
	Host string
	// Login is the authenticated account, if the provider can determine it.
	Login string
	// Method describes the credential kind, such as "token" or "GitHub App
	// installation". It never contains the credential.
	Method string
	// Scopes lists OAuth scopes when the host reports them.
	Scopes []string
}

// Label is an issue or pull request label.
type Label struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Color       string `json:"color"`
}

// Milestone is an issue or pull request milestone.
type Milestone struct {
	Number      int        `json:"number"`
	Title       string     `json:"title"`
	Description string     `json:"description"`
	DueOn       *time.Time `json:"dueOn"`
}

// Invocation identifies one logical tool invocation across worker retries.
// The service records PreparedAt durably before running the command, so every
// retry of the same invocation sees the same Key and PreparedAt. Commands use
// them to recognize a remote write an earlier attempt already made.
type Invocation struct {
	// Key is an opaque, stable identifier derived from the session and the
	// host's invocation key. It is not secret but should not be displayed.
	Key string
	// PreparedAt is the time recorded before the first attempt executed.
	PreparedAt time.Time
	// Retry reports that an earlier attempt may have executed: the prepare
	// record already existed. First attempts never deduplicate, so a new
	// invocation that repeats an earlier write performs it.
	Retry bool

	ledger *invocationLedger
}

type invocationLedger struct {
	mu     sync.Mutex
	counts map[string]int
}

type invocationKey struct{}

// WithInvocation attaches the invocation identity to ctx. Each call starts a
// fresh occurrence ledger, so attach it once per attempt.
func WithInvocation(ctx context.Context, invocation Invocation) context.Context {
	invocation.ledger = &invocationLedger{counts: make(map[string]int)}
	return context.WithValue(ctx, invocationKey{}, invocation)
}

// InvocationFrom returns the identity supplied by WithInvocation.
func InvocationFrom(ctx context.Context) (Invocation, bool) {
	invocation, ok := ctx.Value(invocationKey{}).(Invocation)
	return invocation, ok
}

// Occurrence counts calls with the same operation digest during this
// attempt and returns the 1-based count. A retry runs the same script in the
// same order, so the nth identical write of a retry corresponds to the nth
// identical write of the original attempt. Without a ledger it returns 1.
func (i Invocation) Occurrence(digest string) int {
	if i.ledger == nil {
		return 1
	}
	i.ledger.mu.Lock()
	defer i.ledger.mu.Unlock()
	i.ledger.counts[digest]++
	return i.ledger.counts[digest]
}

// HTTPError is a failed forge API request, formatted like GitHub CLI's
// api.HTTPError so gh output matches: "HTTP 404: Not Found (URL)".
type HTTPError struct {
	StatusCode int
	// Message is the API's message followed by its detailed error
	// messages, one per line.
	Message string
	// URL is the request URL without query parameters or credentials.
	URL string
}

func (e *HTTPError) Error() string {
	if first, rest, ok := strings.Cut(e.Message, "\n"); ok {
		return fmt.Sprintf("HTTP %d: %s (%s)\n%s", e.StatusCode, first, e.URL, rest)
	} else if e.Message != "" {
		return fmt.Sprintf("HTTP %d: %s (%s)", e.StatusCode, e.Message, e.URL)
	}
	return fmt.Sprintf("HTTP %d (%s)", e.StatusCode, e.URL)
}

// Unwrap lets callers test for fs.ErrNotExist (404) and fs.ErrPermission
// (401 and 403).
func (e *HTTPError) Unwrap() error {
	switch e.StatusCode {
	case 404:
		return fs.ErrNotExist
	case 401, 403:
		return fs.ErrPermission
	}
	return nil
}
