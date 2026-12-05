// Package scm defines the immutable repository reads and guarded branch writes
// used by a virtual workspace. Implementations may use a remote service.
package scm

import (
	"context"
	"errors"
	"io/fs"
	"time"
)

// ErrConflict means that the branch no longer points at the expected parent.
var ErrConflict = errors.New("branch has moved")

// ErrUnsupported means the provider cannot perform an operation with the
// guarantees its caller requested.
var ErrUnsupported = errors.ErrUnsupported

type commitTimeKey struct{}

// WithCommitTime supplies the original author/committer timestamp when
// publishing a saved local commit. A publisher can reconstruct the same Git
// object ID across retries and identify an already acknowledged transition.
func WithCommitTime(ctx context.Context, timestamp time.Time) context.Context {
	return context.WithValue(ctx, commitTimeKey{}, timestamp.UTC().Truncate(time.Second))
}

// CommitTime returns the optional timestamp supplied by WithCommitTime.
func CommitTime(ctx context.Context) (time.Time, bool) {
	timestamp, ok := ctx.Value(commitTimeKey{}).(time.Time)
	return timestamp, ok
}

// Entry is an immediate child of a directory. Mode includes file type bits.
type Entry struct {
	Name string
	Mode fs.FileMode
}

// Change is a repository-relative file replacement or deletion. A zero Mode
// denotes a regular, non-executable file. Directories are implicit in Git.
type Change struct {
	Path   string
	Data   []byte
	Delete bool
	Mode   fs.FileMode
}

type Commit struct {
	ID      string
	Message string
	Parents []string
	// Author is who wrote the commit and when, if the provider reports it.
	Author Signature
}

// Signature identifies a commit's author and the time it was written.
type Signature struct {
	Name  string
	Email string
	When  time.Time
}

// AuthorProvider optionally reports the author identity that Publish records
// in commits for repo, so pending local commits can show it before push.
type AuthorProvider interface {
	PublishAuthor(repo string) (name, email string, ok bool)
}

// Provider resolves mutable references to immutable commit IDs. ReadDir,
// ReadFile and Log take commit IDs. Repository paths are slash-separated and
// relative, with "" denoting the root directory. Missing objects wrap
// fs.ErrNotExist. Implementations must enforce their caller's access policy.
type Provider interface {
	Resolve(ctx context.Context, repo, ref string) (string, error)
	ReadDir(ctx context.Context, repo, commit, dir string) ([]Entry, error)
	ReadFile(ctx context.Context, repo, commit, path string) ([]byte, error)
	Branches(ctx context.Context, repo string) ([]string, error)
	Log(ctx context.Context, repo, commit string, limit int) ([]Commit, error)

	// Publish creates one commit on branch, conditional on its tip still
	// equaling parent. It may acknowledge a retry of a commit already
	// published on the branch. ErrConflict leaves the branch untouched.
	Publish(ctx context.Context, repo, branch, parent string, changes []Change, message string) (string, error)
}

// SearchPreparer optionally accelerates recursive searches at a pinned commit.
// Implementations must enforce repository access before fetching or consulting
// warmed data and fall back to ordinary reads if preparation is unavailable.
type SearchPreparer interface {
	PrepareSearch(ctx context.Context, repo, commit string) error
}
