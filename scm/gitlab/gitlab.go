// Package gitlab uses GitLab REST API v4 for repository reads and supports
// conditional publication through Git Smart HTTP.
package gitlab

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/Suhaibinator/AgentFS/internal/ratelimit"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/githttp"
	"github.com/Suhaibinator/AgentFS/scm/internal/rest"
)

// Provider reads GitLab repositories using the configured token's access.
// Repository identifiers may be numeric project IDs or full namespace paths.
type Provider struct {
	client     *rest.Client
	publishers sync.Map
}

var (
	_ scm.Provider  = (*Provider)(nil)
	_ scm.TagLister = (*Provider)(nil)
)

// New constructs a GitLab provider. baseURL is the REST API root, including
// /api/v4. An empty URL selects GitLab.com. A nil HTTP client uses the default
// transport. An empty token permits anonymous access to public repositories.
func New(baseURL, token string, client *http.Client) (*Provider, error) {
	if baseURL == "" {
		baseURL = "https://gitlab.com/api/v4"
	}
	headers := make(http.Header)
	if token != "" {
		headers.Set("PRIVATE-TOKEN", token)
	}
	// GitLab limits each user; Git over HTTP counts separately from the API.
	client = ratelimit.Wrap(client, ratelimit.Options{Policy: ratelimit.GitLab})
	api, err := rest.New(baseURL, client, headers)
	if err != nil {
		return nil, err
	}
	return &Provider{client: api}, nil
}

func escapeSegment(segment string) string {
	// GitLab accepts fully URL-encoded path parameters, including literal plus signs.
	return strings.ReplaceAll(url.PathEscape(segment), "+", "%2B")
}

func projectPath(repo string) string {
	return "/projects/" + escapeSegment(repo)
}

func repositoryPath(repo string) string {
	return projectPath(repo) + "/repository"
}

func (p *Provider) get(ctx context.Context, endpoint string, query url.Values, out any) (http.Header, error) {
	headers, err := p.client.Do(ctx, http.MethodGet, endpoint, query, nil, out)
	switch rest.Status(err) {
	case http.StatusNotFound:
		return nil, fmt.Errorf("GitLab repository resource: %w", fs.ErrNotExist)
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, fmt.Errorf("GitLab repository access: %w", fs.ErrPermission)
	default:
		return headers, err
	}
}

type commitRecord struct {
	ID          string   `json:"id"`
	Message     string   `json:"message"`
	Parents     []string `json:"parent_ids"`
	AuthorName  string   `json:"author_name"`
	AuthorEmail string   `json:"author_email"`
	AuthorDate  string   `json:"authored_date"`
}

func (p *Provider) Resolve(ctx context.Context, repo, ref string) (string, error) {
	if ref == "" || ref == "HEAD" {
		var project struct {
			DefaultBranch string `json:"default_branch"`
		}
		if _, err := p.get(ctx, projectPath(repo), nil, &project); err != nil {
			return "", err
		}
		if project.DefaultBranch == "" {
			return "", fs.ErrNotExist
		}
		ref = project.DefaultBranch
	}
	if ref == "." || ref == ".." {
		return "", fs.ErrNotExist
	}
	var commit commitRecord
	if _, err := p.get(ctx, repositoryPath(repo)+"/commits/"+escapeSegment(ref), nil, &commit); err != nil {
		return "", err
	}
	if commit.ID == "" {
		return "", fmt.Errorf("GitLab returned an empty commit ID for %q", ref)
	}
	return commit.ID, nil
}

type treeEntry struct {
	Name string `json:"name"`
	Mode string `json:"mode"`
	OID  string `json:"id"`
}

func (e treeEntry) entry() (githttp.TreeEntry, error) {
	var mode fs.FileMode
	switch e.Mode {
	case "040000", "40000":
		mode = fs.ModeDir | 0o755
	case "100644":
		mode = 0o644
	case "100755":
		mode = 0o755
	case "120000":
		mode = fs.ModeSymlink | 0o777
	case "160000":
		mode = fs.ModeIrregular
	default:
		return githttp.TreeEntry{}, fmt.Errorf("GitLab returned unsupported tree mode %q for %q", e.Mode, e.Name)
	}
	if !validPath(e.Name) || strings.Contains(e.Name, "/") {
		return githttp.TreeEntry{}, fmt.Errorf("GitLab returned invalid tree entry name %q", e.Name)
	}
	return githttp.TreeEntry{Name: e.Name, Mode: mode, OID: e.OID}, nil
}

func validPath(name string) bool {
	return name != "." && fs.ValidPath(name) && strings.IndexByte(name, 0) == -1
}

func (p *Provider) ReadDir(ctx context.Context, repo, commit, dir string) ([]scm.Entry, error) {
	children, err := p.ListTree(ctx, repo, commit, dir)
	if err != nil {
		return nil, err
	}
	entries := make([]scm.Entry, 0, len(children))
	for _, child := range children {
		entries = append(entries, scm.Entry{Name: child.Name, Mode: child.Mode})
	}
	return entries, nil
}

// ListTree returns the immediate tree children, including their Git object
// IDs, from the immutable commit.
func (p *Provider) ListTree(ctx context.Context, repo, commit, dir string) ([]githttp.TreeEntry, error) {
	if commit == "" || (dir != "" && !validPath(dir)) {
		return nil, &fs.PathError{Op: "readdir", Path: dir, Err: fs.ErrInvalid}
	}
	entries, err := p.readTree(ctx, repo, commit, dir)
	if err != nil {
		return nil, &fs.PathError{Op: "readdir", Path: dir, Err: err}
	}
	// GitLab releases before 17.7 return an empty list for a missing
	// directory. Distinguish that from an existing empty tree.
	if dir != "" && len(entries) == 0 {
		parent := path.Dir(dir)
		if parent == "." {
			parent = ""
		}
		children, err := p.readTree(ctx, repo, commit, parent)
		if err != nil {
			return nil, &fs.PathError{Op: "readdir", Path: dir, Err: err}
		}
		name := path.Base(dir)
		for _, child := range children {
			if child.Name == name && child.Mode.IsDir() {
				return entries, nil
			}
		}
		return nil, &fs.PathError{Op: "readdir", Path: dir, Err: fs.ErrNotExist}
	}
	return entries, nil
}

func (p *Provider) readTree(ctx context.Context, repo, commit, dir string) ([]githttp.TreeEntry, error) {
	query := url.Values{"ref": {commit}}
	if dir != "" {
		query.Set("path", dir)
	}
	records, err := list[treeEntry](ctx, p, repositoryPath(repo)+"/tree", query, 0)
	if err != nil {
		return nil, err
	}
	entries := make([]githttp.TreeEntry, 0, len(records))
	for _, record := range records {
		entry, err := record.entry()
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	return entries, nil
}

func (p *Provider) ReadFile(ctx context.Context, repo, commit, name string) ([]byte, error) {
	if commit == "" || !validPath(name) {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrInvalid}
	}
	var contents []byte
	query := url.Values{"ref": {commit}}
	endpoint := repositoryPath(repo) + "/files/" + escapeSegment(name) + "/raw"
	if _, err := p.get(ctx, endpoint, query, &contents); err != nil {
		return nil, &fs.PathError{Op: "read", Path: name, Err: err}
	}
	return contents, nil
}

func (p *Provider) Branches(ctx context.Context, repo string) ([]string, error) {
	type branch struct {
		Name string `json:"name"`
	}
	records, err := list[branch](ctx, p, repositoryPath(repo)+"/branches", make(url.Values), 0)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(records))
	for _, record := range records {
		names = append(names, record.Name)
	}
	sort.Strings(names)
	return names, nil
}

// Tags lists the project's tags with the commits they point to, sorted by
// name. It skips tags whose names fail scm.ValidTagName.
func (p *Provider) Tags(ctx context.Context, repo string) ([]scm.Tag, error) {
	type tag struct {
		Name   string `json:"name"`
		Commit struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	records, err := list[tag](ctx, p, repositoryPath(repo)+"/tags", make(url.Values), 0)
	if err != nil {
		return nil, err
	}
	tags := make([]scm.Tag, 0, len(records))
	for _, record := range records {
		if strings.ContainsAny(record.Commit.ID, "/\x00") {
			return nil, fmt.Errorf("GitLab returned an invalid commit for tag %q", record.Name)
		}
		if !scm.ValidTagName(record.Name) {
			continue
		}
		tags = append(tags, scm.Tag{Name: record.Name, Commit: record.Commit.ID})
	}
	sort.Slice(tags, func(i, j int) bool { return tags[i].Name < tags[j].Name })
	return tags, nil
}

func (p *Provider) Log(ctx context.Context, repo, commit string, limit int) ([]scm.Commit, error) {
	if commit == "" {
		return nil, fs.ErrInvalid
	}
	if limit <= 0 {
		return nil, nil
	}
	query := url.Values{"ref_name": {commit}, "first_parent": {"true"}}
	records, err := list[commitRecord](ctx, p, repositoryPath(repo)+"/commits", query, limit)
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, fs.ErrNotExist
	}
	commits := make([]scm.Commit, 0, len(records))
	for _, record := range records {
		author := githttp.Person{Name: record.AuthorName, Email: record.AuthorEmail, Date: record.AuthorDate}
		commits = append(commits, scm.Commit{ID: record.ID, Message: record.Message, Parents: record.Parents, Author: author.Signature()})
	}
	return commits, nil
}

func list[T any](ctx context.Context, p *Provider, endpoint string, query url.Values, limit int) ([]T, error) {
	pageSize := 100
	if limit > 0 && limit < pageSize {
		pageSize = limit
	}
	query.Set("per_page", strconv.Itoa(pageSize))
	var results []T
	for page := 1; ; {
		query.Set("page", strconv.Itoa(page))
		var records []T
		headers, err := p.get(ctx, endpoint, query, &records)
		if err != nil {
			return nil, err
		}
		results = append(results, records...)
		if limit > 0 && len(results) >= limit {
			return results[:limit], nil
		}
		next, err := nextPage(headers)
		if err != nil {
			return nil, err
		}
		if next == 0 {
			return results, nil
		}
		if next <= page {
			return nil, fmt.Errorf("GitLab returned non-increasing next page %d", next)
		}
		page = next
	}
}

func nextPage(headers http.Header) (int, error) {
	value := headers.Get("X-Next-Page")
	if value == "" {
		for _, line := range headers.Values("Link") {
			for link := range strings.SplitSeq(line, ",") {
				target, relation, ok := strings.Cut(strings.TrimSpace(link), ">;")
				if !ok || !strings.Contains(relation, `rel="next"`) {
					continue
				}
				u, err := url.Parse(strings.TrimPrefix(target, "<"))
				if err != nil {
					return 0, fmt.Errorf("GitLab next page: %w", err)
				}
				// Keep the configured host, resource, and filters on every page.
				value = u.Query().Get("page")
			}
		}
	}
	if value == "" {
		return 0, nil
	}
	page, err := strconv.Atoi(value)
	if err != nil || page < 1 {
		return 0, fmt.Errorf("GitLab returned invalid next page %q", value)
	}
	return page, nil
}

// WithGitHTTP configures conditional publication for repo using its Smart HTTP
// clone URL and separately configured credentials. It uses the GitLab REST
// API to read pinned tree metadata when building the commit.
func (p *Provider) WithGitHTTP(repo string, config githttp.Config) error {
	if !validPath(repo) {
		return fmt.Errorf("GitLab project must be an ID or namespace path: %w", fs.ErrInvalid)
	}
	config.ListTree = func(ctx context.Context, commit, dir string) ([]githttp.TreeEntry, error) {
		return p.ListTree(ctx, repo, commit, dir)
	}
	if config.IsAncestor == nil {
		config.IsAncestor = githttp.AncestorFromLog(func(ctx context.Context, tip string, limit int) ([]scm.Commit, error) {
			return p.Log(ctx, repo, tip, limit)
		})
	}
	config.Client = ratelimit.Wrap(config.Client, ratelimit.Options{Policy: ratelimit.GitLab, Bucket: "git"})
	publisher, err := githttp.New(config)
	if err != nil {
		return err
	}
	p.publishers.Store(repo, publisher)
	return nil
}

func (p *Provider) PublishAuthor(repo string) (string, string, bool) {
	publisher, ok := p.publishers.Load(repo)
	if !ok {
		return "", "", false
	}
	name, email := publisher.(*githttp.Publisher).Author()
	return name, email, true
}

func (p *Provider) Publish(ctx context.Context, repo, branch, parent string, changes []scm.Change, message string) (string, error) {
	publisher, ok := p.publishers.Load(repo)
	if !ok {
		// The REST commit endpoint has per-file last_commit_id checks
		// and has no expected branch-head parameter.
		return "", fmt.Errorf("atomic GitLab publication requires Smart HTTP configuration for %q: %w", repo, scm.ErrUnsupported)
	}
	return publisher.(*githttp.Publisher).Publish(ctx, branch, parent, changes, message)
}
