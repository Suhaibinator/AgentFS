package gh

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
)

// Retry safety. The AgentFS service may run a command more than once for
// one tool invocation (a worker crash after a remote write but before the
// session commit). Writes therefore check for the effect of an earlier
// attempt before acting:
//
//   - Creates of comments, issues and reviews look for an identical item by
//     the same actor created inside the retry window: from ClockSkew before
//     the invocation was prepared until MaxAttemptDuration (plus ClockSkew)
//     after it; see FindPrior and CreateCommentOnce. GitHub records times to
//     the second and does not say which invocation made a write, so an
//     identical write by the same account inside that window (another
//     invocation of this session moments earlier, or another session using
//     the same account) is indistinguishable from the earlier attempt's and
//     is treated as it. Keep ClockSkew small.
//   - pr create treats "already exists" for the same head and base with a
//     matching title and body as success.
//   - Edits, ready, review and merge read the current state and skip work
//     that is already done.

// RetryWindow returns the earliest time a write from an earlier attempt of
// this invocation could carry. ok is false on a first attempt and when the
// command runs without an invocation identity (outside the service); writes
// are then not deduplicated.
func (inv *Invocation) RetryWindow(ctx context.Context) (since time.Time, ok bool) {
	identity, ok := scm.InvocationFrom(ctx)
	if !ok || !identity.Retry || identity.PreparedAt.IsZero() {
		return time.Time{}, false
	}
	return identity.PreparedAt.Add(-inv.ClockSkew()), true
}

// InRetryWindow reports whether a remote write at t could be an earlier
// attempt's: on a retry, from ClockSkew before the invocation was prepared
// until MaxAttemptDuration plus ClockSkew after it.
func (inv *Invocation) InRetryWindow(ctx context.Context, t time.Time) bool {
	since, ok := inv.RetryWindow(ctx)
	if !ok || t.Before(since) {
		return false
	}
	identity, _ := scm.InvocationFrom(ctx)
	return !t.After(identity.PreparedAt.Add(inv.MaxAttemptDuration() + inv.ClockSkew()))
}

// Digest identifies a write's content for Occurrence counting.
func Digest(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// FindPrior returns the item an earlier attempt of this invocation created
// for the same write, if any. digest identifies the write (operation and
// content); items are candidates already filtered to the same actor and
// content; created returns an item's creation time. When this is the nth
// identical write of the attempt, the nth matching item created inside the
// retry window is the earlier attempt's, so a script that legitimately posts
// the same comment twice still posts twice.
func FindPrior[T any](ctx context.Context, inv *Invocation, digest string, items []T, created func(T) time.Time) (T, bool) {
	var zero T
	if _, ok := inv.RetryWindow(ctx); !ok {
		return zero, false
	}
	identity, _ := scm.InvocationFrom(ctx)
	occurrence := identity.Occurrence(digest)
	var recent []T
	for _, item := range items {
		if inv.InRetryWindow(ctx, created(item)) {
			recent = append(recent, item)
		}
	}
	slices.SortStableFunc(recent, func(a, b T) int { return cmp.Compare(created(a).UnixNano(), created(b).UnixNano()) })
	if occurrence <= len(recent) {
		return recent[occurrence-1], true
	}
	return zero, false
}

// SameText compares bodies as GitHub stores them: line endings normalized
// and trailing whitespace ignored. Control characters are compared in the
// caret notation the forge client reads them back in.
func SameText(a, b string) bool { return normalizeText(a) == normalizeText(b) }

func normalizeText(s string) string {
	return strings.TrimRight(strings.ReplaceAll(sanitizeText(s), "\r\n", "\n"), " \t\n")
}

// CreateCommentOnce adds a comment to an issue or pull request unless an
// earlier attempt of this invocation already added the same comment.
func CreateCommentOnce(ctx context.Context, inv *Invocation, repo *Repo, number int, body string) (*scm.Comment, error) {
	commenter, err := Capability[scm.Commenter](inv, repo)
	if err != nil {
		return nil, err
	}
	if since, ok := inv.RetryWindow(ctx); ok {
		viewer, err := repo.Forge.Viewer(ctx)
		if err != nil {
			return nil, err
		}
		comments, err := commenter.ListComments(ctx, repo.FullName(), number, scm.CommentListOptions{Since: since})
		if err != nil {
			return nil, err
		}
		var mine []scm.Comment
		for _, c := range comments {
			if strings.EqualFold(c.Author.Login, viewer.Login) && SameText(c.Body, body) {
				mine = append(mine, c)
			}
		}
		digest := Digest("comment", repo.Host, repo.FullName(), strconv.Itoa(number), normalizeText(body))
		if prior, ok := FindPrior(ctx, inv, digest, mine, func(c scm.Comment) time.Time { return c.CreatedAt }); ok {
			return &prior, nil
		}
	}
	return commenter.CreateComment(ctx, repo.FullName(), number, body)
}
