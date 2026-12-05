// Package scm defines the immutable repository reads and guarded branch writes
// used by a virtual workspace. Implementations may use a remote service.
package scm

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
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
// ReadFile and Log take commit IDs. Resolve accepts "HEAD" or "" for the
// default branch, a branch name, "refs/heads/<branch>", "refs/tags/<tag>"
// (peeling an annotated tag to its commit) and a full commit ID, and may
// accept a unique abbreviated commit ID of at least four hex digits. Repository paths are slash-separated and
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

// Tag names a tag, without the refs/tags/ prefix, and the commit it points
// to after peeling annotated tag objects. Commit is empty when the tag does
// not point to a commit.
type Tag struct {
	Name   string
	Commit string
}

// TagLister optionally lists a repository's tags, sorted by name.
// Implementations should skip tags whose names fail ValidTagName, so that one
// such tag does not hide the others. Wrappers that embed a Provider must
// forward Tags to the provider they wrap.
type TagLister interface {
	Tags(ctx context.Context, repo string) ([]Tag, error)
}

// ListTags lists repo's tags through provider. It wraps ErrUnsupported when
// the provider cannot list tags.
func ListTags(ctx context.Context, provider Provider, repo string) ([]Tag, error) {
	lister, ok := provider.(TagLister)
	if !ok {
		return nil, fmt.Errorf("listing tags: %w", ErrUnsupported)
	}
	return lister.Tags(ctx, repo)
}

// MaxTagName bounds a tag name in bytes, so that it fits the detached HEAD
// label recorded in session state.
const MaxTagName = 1024

// ValidTagName reports whether name is an acceptable tag name. It follows
// the reference name rules of git check-ref-format: no control characters,
// space or any of ~^:?*[\, no "..", "@{" or "//", no component that starts
// with "." or ends with ".lock", and no leading "/" or trailing "/" or ".".
// It also rejects names git accepts but the workspace cannot show or record
// safely: a leading "-", invalid UTF-8, C1 control characters and names
// longer than MaxTagName bytes. Providers skip tags with such names.
func ValidTagName(name string) bool {
	if name == "" || len(name) > MaxTagName || !utf8.ValidString(name) ||
		strings.HasPrefix(name, "-") || strings.HasPrefix(name, "/") ||
		strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".") ||
		strings.Contains(name, "..") || strings.Contains(name, "@{") || strings.Contains(name, "//") {
		return false
	}
	for _, c := range name {
		if unicode.IsControl(c) || strings.ContainsRune(" ~^:?*[\\", c) {
			return false
		}
	}
	for component := range strings.SplitSeq(name, "/") {
		if strings.HasPrefix(component, ".") || strings.HasSuffix(component, ".lock") {
			return false
		}
	}
	return true
}

// SearchPreparer optionally accelerates recursive searches at a pinned commit.
// Implementations must enforce repository access before fetching or consulting
// warmed data and fall back to ordinary reads if preparation is unavailable.
type SearchPreparer interface {
	PrepareSearch(ctx context.Context, repo, commit string) error
}
