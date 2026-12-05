package fakegithub

import (
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// Owner: foundation. Issue and pull request conversation comments.

// Comment is a conversation comment.
type Comment struct {
	ID        int64
	Author    string
	Body      string
	CreatedAt time.Time
	UpdatedAt time.Time
	// Association is the author association, such as OWNER or NONE.
	Association string
}

// NodeID returns a GraphQL node ID.
func (c *Comment) NodeID() string { return fmt.Sprintf("IC_%d", c.ID) }

// AddComment adds a comment to an issue or pull request. Call with the lock
// held or before requests start.
func (s *Server) AddComment(repo *Repo, number int, author, body string) *Comment {
	s.addActor(author, "", "User")
	now := s.Tick()
	c := &Comment{ID: s.NextID(), Author: author, Body: body, CreatedAt: now, UpdatedAt: now, Association: "NONE"}
	repo.Comments[number] = append(repo.Comments[number], c)
	return c
}

// CommentURL returns a comment's web URL.
func (s *Server) CommentURL(repo *Repo, number int, c *Comment) string {
	kind := "issues"
	if repo.Pulls[number] != nil {
		kind = "pull"
	}
	return s.WebURL(fmt.Sprintf("%s/%s/%d#issuecomment-%d", repo.FullName(), kind, number, c.ID))
}

// CommentREST renders the REST comment object.
func (s *Server) CommentREST(repo *Repo, number int, c *Comment) map[string]any {
	user := s.User(c.Author)
	return map[string]any{
		"id": c.ID, "node_id": c.NodeID(), "user": user.REST(), "body": c.Body,
		"author_association": c.Association, "html_url": s.CommentURL(repo, number, c),
		"created_at": Time(c.CreatedAt), "updated_at": Time(c.UpdatedAt),
	}
}

func (s *Server) commentTarget(w http.ResponseWriter, r *http.Request) (*Repo, int) {
	repo := s.repoFromPath(w, r)
	if repo == nil {
		return nil, 0
	}
	number, err := strconv.Atoi(r.PathValue("number"))
	if err != nil || (repo.Issues[number] == nil && repo.Pulls[number] == nil) {
		NotFound(w)
		return nil, 0
	}
	return repo, number
}

func init() {
	HandleREST("GET /repos/{owner}/{repo}/issues/{number}/comments", func(s *Server, w http.ResponseWriter, r *http.Request) {
		repo, number := s.commentTarget(w, r)
		if repo == nil {
			return
		}
		var since time.Time
		if value := r.URL.Query().Get("since"); value != "" {
			parsed, err := time.Parse(time.RFC3339, value)
			if err != nil {
				ValidationFailed(w, "invalid since")
				return
			}
			since = parsed
		}
		items := []map[string]any{}
		for _, c := range repo.Comments[number] {
			if c.UpdatedAt.Before(since) {
				continue
			}
			items = append(items, s.CommentREST(repo, number, c))
		}
		Paginate(w, r, items)
	})
	HandleREST("POST /repos/{owner}/{repo}/issues/{number}/comments", func(s *Server, w http.ResponseWriter, r *http.Request) {
		repo, number := s.commentTarget(w, r)
		if repo == nil {
			return
		}
		var in struct {
			Body string `json:"body"`
		}
		if err := DecodeBody(r, &in); err != nil || in.Body == "" {
			ValidationFailed(w, "Body cannot be blank")
			return
		}
		c := s.AddComment(repo, number, s.Viewer, in.Body)
		writeJSON(w, http.StatusCreated, s.CommentREST(repo, number, c))
	})
}

// Paginate writes a page of items using per_page and page, with a Link
// header for the next page as GitHub does.
func Paginate[T any](w http.ResponseWriter, r *http.Request, items []T) {
	perPage, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
	if perPage <= 0 {
		perPage = 30
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page <= 0 {
		page = 1
	}
	start := min((page-1)*perPage, len(items))
	end := min(start+perPage, len(items))
	if end < len(items) {
		next := *r.URL
		query := next.Query()
		query.Set("page", strconv.Itoa(page+1))
		next.RawQuery = query.Encode()
		w.Header().Set("Link", fmt.Sprintf("<https://%s%s>; rel=\"next\"", r.Host, next.RequestURI()))
	}
	writeJSON(w, http.StatusOK, items[start:end])
}
