// Package gitea implements immutable repository reads and conditional publication for Gitea.
package gitea

import (
	"context"
	"encoding/base64"
	"errors"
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

const pageSize = 50

// Provider uses the Gitea API endpoint and credentials configured by its caller.
type Provider struct {
	client     *rest.Client
	publishers sync.Map
}

var (
	_ scm.Provider   = (*Provider)(nil)
	_ scm.TagLister  = (*Provider)(nil)
	_ scm.TreeLister = (*Provider)(nil)
)

// New uses a Gitea API root, including any installation subpath and /api/v1.
// Pass an empty token to access public repositories anonymously. Gitea and
// Forgejo leave rate limiting to a reverse proxy, which limits by client
// address, so the limits are shared by every token on the host, including
// Git pushes.
func New(baseURL, token string, client *http.Client) (*Provider, error) {
	headers := make(http.Header)
	if token != "" {
		headers.Set("Authorization", "token "+token)
	}
	client = ratelimit.Wrap(client, ratelimit.Options{Policy: ratelimit.Generic})
	c, err := rest.New(baseURL, client, headers)
	if err != nil {
		return nil, err
	}
	return &Provider{client: c}, nil
}

func repoPath(repo string, endpoint ...string) (string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || !validComponent(owner) || !validComponent(name) {
		return "", fmt.Errorf("Gitea repository must be owner/name: %w", fs.ErrInvalid)
	}
	return rest.Path(append([]string{"repos", owner, name}, endpoint...)...), nil
}

func validComponent(name string) bool {
	return name != "." && fs.ValidPath(name) && !strings.ContainsAny(name, "/\\\x00")
}

func (p *Provider) get(ctx context.Context, endpoint string, query url.Values, out any) (http.Header, error) {
	headers, err := p.client.Do(ctx, http.MethodGet, endpoint, query, nil, out)
	switch rest.Status(err) {
	case http.StatusNotFound:
		err = fmt.Errorf("%w: %w", fs.ErrNotExist, err)
	case http.StatusUnauthorized, http.StatusForbidden:
		err = fmt.Errorf("%w: %w", fs.ErrPermission, err)
	}
	return headers, err
}

type commitResponse struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string         `json:"message"`
		Author  githttp.Person `json:"author"`
	} `json:"commit"`
	Parents []struct {
		SHA string `json:"sha"`
	} `json:"parents"`
}

func (p *Provider) Resolve(ctx context.Context, repo, ref string) (string, error) {
	if ref == "HEAD" {
		ref = ""
	}
	endpoint, err := repoPath(repo, "commits")
	if err != nil {
		return "", err
	}
	// The single-commit route takes a path segment. The list route accepts
	// the whole ref as a query parameter, including slashes.
	var page []commitResponse
	_, err = p.get(ctx, endpoint, commitQuery(ref, 1), &page)
	if rest.Status(err) == http.StatusConflict {
		return "", fmt.Errorf("%w: %w", fs.ErrNotExist, err)
	}
	if err != nil {
		return "", err
	}
	if len(page) == 0 {
		return "", fs.ErrNotExist
	}
	if page[0].SHA == "" {
		return "", errors.New("Gitea returned a commit without a SHA")
	}
	return page[0].SHA, nil
}

type treeEntry struct {
	Path string `json:"path"`
	Mode string `json:"mode"`
	SHA  string `json:"sha"`
}

func (e treeEntry) fileMode() (fs.FileMode, error) {
	mode, err := strconv.ParseUint(e.Mode, 8, 32)
	if err != nil {
		return 0, fmt.Errorf("invalid Gitea tree mode %q: %w", e.Mode, err)
	}
	switch mode & 0170000 {
	case 0040000:
		return fs.ModeDir | 0755, nil
	case 0100000:
		return fs.FileMode(mode & 0777), nil
	case 0120000:
		return fs.ModeSymlink | 0777, nil
	case 0160000:
		return fs.ModeIrregular, nil // gitlink, not an in-repository directory
	default:
		return 0, fmt.Errorf("unsupported Gitea tree mode %q: %w", e.Mode, errors.ErrUnsupported)
	}
}

func (p *Provider) tree(ctx context.Context, repo, sha string) ([]treeEntry, error) {
	if !validComponent(sha) {
		return nil, fs.ErrInvalid
	}
	endpoint, err := repoPath(repo, "git", "trees", sha)
	if err != nil {
		return nil, err
	}
	var entries []treeEntry
	for page := 1; ; page++ {
		var response struct {
			Entries   []treeEntry `json:"tree"`
			Truncated bool        `json:"truncated"`
		}
		query := url.Values{"page": {strconv.Itoa(page)}, "per_page": {strconv.Itoa(pageSize)}}
		if _, err := p.get(ctx, endpoint, query, &response); err != nil {
			// The tree endpoint also reports unknown object IDs as invalid arguments.
			if rest.Status(err) == http.StatusBadRequest {
				err = fmt.Errorf("%w: %w", fs.ErrNotExist, err)
			}
			return nil, err
		}
		entries = append(entries, response.Entries...)
		if !response.Truncated {
			return entries, nil
		}
		if len(response.Entries) == 0 {
			return nil, errors.New("Gitea returned an empty truncated tree page")
		}
	}
}

func (p *Provider) lookup(ctx context.Context, repo, treeSHA, name string) (treeEntry, error) {
	if !fs.ValidPath(name) || name == "." || strings.ContainsRune(name, 0) {
		return treeEntry{}, fs.ErrInvalid
	}
	for {
		component, remaining, more := strings.Cut(name, "/")
		entries, err := p.tree(ctx, repo, treeSHA)
		if err != nil {
			return treeEntry{}, err
		}
		var next treeEntry
		for _, entry := range entries {
			if entry.Path == component {
				next = entry
				break
			}
		}
		if next.Path == "" {
			return treeEntry{}, fs.ErrNotExist
		}
		if !more {
			return next, nil
		}
		mode, err := next.fileMode()
		if err != nil {
			return treeEntry{}, err
		}
		if !mode.IsDir() {
			return treeEntry{}, fs.ErrNotExist
		}
		name, treeSHA = remaining, next.SHA
	}
}

func (p *Provider) directory(ctx context.Context, repo, commit, dir string) ([]treeEntry, error) {
	sha := commit
	if dir != "" {
		entry, err := p.lookup(ctx, repo, commit, dir)
		if err != nil {
			return nil, err
		}
		mode, err := entry.fileMode()
		if err != nil {
			return nil, err
		}
		if !mode.IsDir() {
			return nil, fs.ErrNotExist
		}
		sha = entry.SHA
	}
	tree, err := p.tree(ctx, repo, sha)
	if err != nil {
		return nil, err
	}
	for _, entry := range tree {
		if entry.Path == "." || !fs.ValidPath(entry.Path) || path.Base(entry.Path) != entry.Path || strings.ContainsRune(entry.Path, 0) {
			return nil, fmt.Errorf("invalid Gitea directory entry %q", entry.Path)
		}
	}
	return tree, nil
}

func (p *Provider) ReadDir(ctx context.Context, repo, commit, dir string) ([]scm.Entry, error) {
	entries, err := p.ListTree(ctx, repo, commit, dir)
	if err != nil {
		return nil, err
	}
	return scm.DirEntries(entries), nil
}

// ListTree lists the immediate children at a pinned commit with their Git object IDs.
func (p *Provider) ListTree(ctx context.Context, repo, commit, dir string) ([]scm.TreeEntry, error) {
	tree, err := p.directory(ctx, repo, commit, dir)
	if err != nil {
		return nil, err
	}
	entries := make([]scm.TreeEntry, 0, len(tree))
	for _, entry := range tree {
		mode, err := entry.fileMode()
		if err != nil {
			return nil, err
		}
		entries = append(entries, scm.TreeEntry{Name: entry.Path, Mode: mode, OID: entry.SHA})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	return entries, nil
}

func (p *Provider) ReadFile(ctx context.Context, repo, commit, name string) ([]byte, error) {
	entry, err := p.lookup(ctx, repo, commit, name)
	if err != nil {
		return nil, err
	}
	mode, err := entry.fileMode()
	if err != nil {
		return nil, err
	}
	if mode.IsDir() {
		return nil, fs.ErrNotExist
	}
	if !mode.IsRegular() && mode&fs.ModeSymlink == 0 {
		return nil, errors.ErrUnsupported
	}
	if !validComponent(entry.SHA) {
		return nil, errors.New("Gitea returned an invalid blob SHA")
	}
	endpoint, err := repoPath(repo, "git", "blobs", entry.SHA)
	if err != nil {
		return nil, err
	}
	var blob struct {
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
	}
	if _, err := p.get(ctx, endpoint, nil, &blob); err != nil {
		return nil, err
	}
	if blob.Encoding != "base64" {
		return nil, fmt.Errorf("unsupported Gitea blob encoding %q", blob.Encoding)
	}
	return base64.StdEncoding.DecodeString(blob.Content)
}

func (p *Provider) Branches(ctx context.Context, repo string) ([]string, error) {
	endpoint, err := repoPath(repo, "branches")
	if err != nil {
		return nil, err
	}
	var branches []string
	for page := 1; ; page++ {
		var response []struct {
			Name string `json:"name"`
		}
		query := url.Values{"page": {strconv.Itoa(page)}, "limit": {strconv.Itoa(pageSize)}}
		headers, err := p.get(ctx, endpoint, query, &response)
		if err != nil {
			return nil, err
		}
		for _, branch := range response {
			branches = append(branches, branch.Name)
		}
		if !hasNext(headers, len(branches), len(response), pageSize) {
			sort.Strings(branches)
			return branches, nil
		}
	}
}

// Tags lists the repository's tags with the commits they point to, sorted by
// name. It skips tags whose names fail scm.ValidTagName.
func (p *Provider) Tags(ctx context.Context, repo string) ([]scm.Tag, error) {
	endpoint, err := repoPath(repo, "tags")
	if err != nil {
		return nil, err
	}
	var tags []scm.Tag
	listed := 0
	for page := 1; ; page++ {
		var response []struct {
			Name   string `json:"name"`
			Commit struct {
				SHA string `json:"sha"`
			} `json:"commit"`
		}
		query := url.Values{"page": {strconv.Itoa(page)}, "limit": {strconv.Itoa(pageSize)}}
		headers, err := p.get(ctx, endpoint, query, &response)
		if err != nil {
			return nil, err
		}
		listed += len(response)
		for _, tag := range response {
			if tag.Commit.SHA != "" && !validComponent(tag.Commit.SHA) {
				return nil, fmt.Errorf("Gitea returned an invalid commit for tag %q", tag.Name)
			}
			if !scm.ValidTagName(tag.Name) {
				continue
			}
			tags = append(tags, scm.Tag{Name: tag.Name, Commit: tag.Commit.SHA})
		}
		if !hasNext(headers, listed, len(response), pageSize) {
			sort.Slice(tags, func(i, j int) bool { return tags[i].Name < tags[j].Name })
			return tags, nil
		}
	}
}

func commitQuery(commit string, limit int) url.Values {
	query := url.Values{
		"limit": {strconv.Itoa(limit)}, "stat": {"false"},
		"verification": {"false"}, "files": {"false"},
	}
	if commit != "" {
		query.Set("sha", commit)
	}
	return query
}

func hasNext(headers http.Header, total, count, requested int) bool {
	if count == 0 {
		return false
	}
	if available, err := strconv.Atoi(headers.Get("X-Total-Count")); err == nil {
		return total < available
	}
	if links := headers.Get("Link"); links != "" {
		return strings.Contains(links, `rel="next"`)
	}
	return count >= requested
}

func (p *Provider) Log(ctx context.Context, repo, commit string, limit int) ([]scm.Commit, error) {
	if commit == "" {
		return nil, fs.ErrInvalid
	}
	endpoint, err := repoPath(repo, "commits")
	if err != nil {
		return nil, err
	}
	var commits []scm.Commit
	size := min(pageSize, limit)
	query := commitQuery(commit, size)
	for page := 1; len(commits) < limit; page++ {
		var response []commitResponse
		query.Set("page", strconv.Itoa(page))
		headers, err := p.get(ctx, endpoint, query, &response)
		if err != nil {
			return nil, err
		}
		for _, item := range response {
			if item.SHA == "" {
				return nil, errors.New("Gitea returned a commit without a SHA")
			}
			commit := scm.Commit{ID: item.SHA, Message: item.Commit.Message, Author: item.Commit.Author.Signature()}
			for _, parent := range item.Parents {
				commit.Parents = append(commit.Parents, parent.SHA)
			}
			commits = append(commits, commit)
			if len(commits) == limit {
				return commits, nil
			}
		}
		if !hasNext(headers, len(commits), len(response), size) {
			break
		}
	}
	return commits, nil
}

// WithGitHTTP configures conditional publication for repo using its Smart HTTP
// clone URL and credentials. Gitea REST supplies tree metadata at the pinned commit.
func (p *Provider) WithGitHTTP(repo string, config githttp.Config) error {
	if _, err := repoPath(repo); err != nil {
		return err
	}
	config.ListTree = func(ctx context.Context, commit, dir string) ([]githttp.TreeEntry, error) {
		return p.ListTree(ctx, repo, commit, dir)
	}
	if config.IsAncestor == nil {
		config.IsAncestor = githttp.AncestorFromLog(func(ctx context.Context, tip string, limit int) ([]scm.Commit, error) {
			return p.Log(ctx, repo, tip, limit)
		})
	}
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
	if _, err := repoPath(repo); err != nil {
		return "", err
	}
	publisher, ok := p.publishers.Load(repo)
	if !ok {
		return "", fmt.Errorf("conditional Gitea publication requires Smart HTTP configuration for %q: %w", repo, scm.ErrUnsupported)
	}
	return publisher.(*githttp.Publisher).Publish(ctx, branch, parent, changes, message)
}
