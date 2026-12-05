package github

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
)

// Owner: foundation. Issue and pull request conversation comments share the
// REST issue comments endpoint.

type restComment struct {
	ID                int64     `json:"id"`
	NodeID            string    `json:"node_id"`
	User              restUser  `json:"user"`
	AuthorAssociation string    `json:"author_association"`
	Body              string    `json:"body"`
	HTMLURL           string    `json:"html_url"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

func (c restComment) comment() scm.Comment {
	author := c.User.actor()
	return scm.Comment{
		ID: c.NodeID, DatabaseID: c.ID, Author: author, AuthorAssociation: c.AuthorAssociation,
		Body: c.Body, URL: c.HTMLURL, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt,
	}
}

func commentsPath(repo string, number int) (string, error) {
	endpoint, err := repoPath(repo)
	if err != nil {
		return "", err
	}
	if number <= 0 {
		return "", errors.New("issue or pull request number must be positive")
	}
	return endpoint + "/issues/" + strconv.Itoa(number) + "/comments", nil
}

// ListComments implements scm.Commenter.
func (p *Provider) ListComments(ctx context.Context, repo string, number int, opts scm.CommentListOptions) ([]scm.Comment, error) {
	endpoint, err := commentsPath(repo, number)
	if err != nil {
		return nil, err
	}
	query := map[string][]string{"per_page": {"100"}}
	if !opts.Since.IsZero() {
		query["since"] = []string{opts.Since.UTC().Format(time.RFC3339)}
	}
	var comments []scm.Comment
	for page := 1; ; page++ {
		query["page"] = []string{strconv.Itoa(page)}
		var batch []restComment
		header, err := p.api(ctx, http.MethodGet, endpoint, query, nil, &batch)
		if err != nil {
			return nil, err
		}
		for _, item := range batch {
			comments = append(comments, item.comment())
			if opts.Limit > 0 && len(comments) == opts.Limit {
				return comments, nil
			}
		}
		if !hasNext(header) || len(batch) == 0 {
			return comments, nil
		}
	}
}

// CreateComment implements scm.Commenter.
func (p *Provider) CreateComment(ctx context.Context, repo string, number int, body string) (*scm.Comment, error) {
	endpoint, err := commentsPath(repo, number)
	if err != nil {
		return nil, err
	}
	var created restComment
	if _, err := p.api(ctx, http.MethodPost, endpoint, nil, map[string]string{"body": body}, &created); err != nil {
		return nil, err
	}
	comment := created.comment()
	return &comment, nil
}
