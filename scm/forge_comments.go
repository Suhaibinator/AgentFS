package scm

import (
	"context"
	"time"
)

// Commenter lists and creates conversation comments on issues and pull
// requests, which share a number space on GitHub.
type Commenter interface {
	// ListComments returns the comments on an issue or pull request in
	// creation order. A nonzero Since limits them to comments created or
	// updated at or after that time.
	ListComments(ctx context.Context, repo string, number int, opts CommentListOptions) ([]Comment, error)
	// CreateComment adds a comment and returns it with its URL.
	CreateComment(ctx context.Context, repo string, number int, body string) (*Comment, error)
}

// CommentListOptions filters ListComments.
type CommentListOptions struct {
	Since time.Time
	// Limit bounds the number of comments returned; zero means all.
	Limit int
}

// Comment is an issue or pull request conversation comment, in the shape of
// gh's comments --json field.
type Comment struct {
	ID                  string    `json:"id"`
	Author              Actor     `json:"author"`
	AuthorAssociation   string    `json:"authorAssociation"`
	Body                string    `json:"body"`
	CreatedAt           time.Time `json:"createdAt"`
	IncludesCreatedEdit bool      `json:"includesCreatedEdit"`
	IsMinimized         bool      `json:"isMinimized"`
	MinimizedReason     string    `json:"minimizedReason"`
	URL                 string    `json:"url,omitempty"`
	ViewerDidAuthor     bool      `json:"viewerDidAuthor"`
	// DatabaseID is the REST comment ID.
	DatabaseID int64     `json:"-"`
	UpdatedAt  time.Time `json:"-"`
}
