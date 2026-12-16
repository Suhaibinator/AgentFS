// Package github implements scm.Provider through the GitHub API.
package github

import (
	"context"
	"encoding/base64"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/Suhaibinator/AgentFS/internal/ratelimit"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/githttp"
	"github.com/Suhaibinator/AgentFS/scm/internal/rest"
)

// Provider uses the credentials and API endpoint configured by its caller.
type Provider struct {
	client     *rest.Client
	mu         sync.RWMutex
	publishers map[string]*githttp.Publisher
	archives   *archiveDownloads
	forge      forgeState
}

var (
	_ scm.Provider   = (*Provider)(nil)
	_ scm.TagLister  = (*Provider)(nil)
	_ scm.TreeLister = (*Provider)(nil)
)

// New uses api.github.com when baseURL is empty. An enterprise API root
// typically ends with /api/v3. A nil client uses the default HTTP transport.
// Requests wait out GitHub's primary and secondary rate limits, shared with
// every provider in the process that uses the same token; a limit that
// does not fit in the request's deadline fails with *scm.RateLimitError.
func New(baseURL, token string, client *http.Client) (*Provider, error) {
	if baseURL == "" {
		baseURL = "https://api.github.com"
	}
	headers := http.Header{}
	headers.Set("Accept", "application/vnd.github+json")
	headers.Set("X-GitHub-Api-Version", scm.APIVersion)
	if token != "" {
		headers.Set("Authorization", "Bearer "+token)
	}
	client = ratelimit.Wrap(client, ratelimit.Options{Policy: ratelimit.GitHub})
	api, err := rest.New(baseURL, client, headers)
	if err != nil {
		return nil, err
	}
	p := &Provider{client: api, publishers: make(map[string]*githttp.Publisher)}
	if err := p.initForge(baseURL, client, headers); err != nil {
		return nil, err
	}
	return p, nil
}

type object struct {
	SHA string `json:"sha"`
}

func (obj object) id() (string, error) {
	if !validSegment(obj.SHA) {
		return "", fmt.Errorf("github returned an invalid object ID")
	}
	return obj.SHA, nil
}

type treeEntry struct {
	Path string `json:"path"`
	Mode string `json:"mode"`
	Type string `json:"type"`
	SHA  string `json:"sha"`
}

func repoPath(repo string) (string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || !validSegment(owner) || !validSegment(name) {
		return "", fmt.Errorf("github repository must be owner/name: %w", fs.ErrInvalid)
	}
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name), nil
}

func validSegment(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\x00")
}

func validPath(s string) bool {
	return s != "." && fs.ValidPath(s) && !strings.ContainsRune(s, 0)
}

func (p *Provider) request(ctx context.Context, method, endpoint string, query url.Values, in, out any) (http.Header, error) {
	header, err := p.client.Do(ctx, method, endpoint, query, in, out)
	if rest.Status(err) == http.StatusNotFound {
		err = fmt.Errorf("%w: %w", fs.ErrNotExist, err)
	}
	return header, err
}

func (p *Provider) Resolve(ctx context.Context, repo, ref string) (string, error) {
	endpoint, err := repoPath(repo)
	if err != nil {
		return "", err
	}
	if ref == "" || ref == "HEAD" {
		var result []object
		_, err := p.request(ctx, http.MethodGet, endpoint+"/commits", url.Values{"per_page": {"1"}}, nil, &result)
		if err != nil {
			return "", err
		}
		if len(result) == 0 {
			return "", fs.ErrNotExist
		}
		return result[0].id()
	}
	// GitHub resolves heads/B but answers tags/T with 422, so a tag keeps its
	// full refs/tags/ name.
	if !strings.HasPrefix(ref, "refs/tags/") {
		ref = strings.TrimPrefix(ref, "refs/")
	}
	if ref == "" || ref == "." || ref == ".." || ref == "refs/tags/" {
		return "", fs.ErrInvalid
	}
	var resolved object
	_, err = p.request(ctx, http.MethodGet, endpoint+"/commits/"+url.PathEscape(ref), url.Values{"per_page": {"1"}}, nil, &resolved)
	if rest.Status(err) == http.StatusUnprocessableEntity {
		// GitHub reports an unknown commit ID as unprocessable.
		err = fmt.Errorf("%w: %w", fs.ErrNotExist, err)
	}
	if err != nil {
		return "", err
	}
	return resolved.id()
}

func (p *Provider) commitTree(ctx context.Context, endpoint, commit string) (string, error) {
	if !validSegment(commit) {
		return "", fs.ErrInvalid
	}
	var result struct {
		Tree object `json:"tree"`
	}
	_, err := p.request(ctx, http.MethodGet, endpoint+"/git/commits/"+url.PathEscape(commit), nil, nil, &result)
	if err != nil {
		return "", err
	}
	return result.Tree.id()
}

func (p *Provider) readTree(ctx context.Context, endpoint, tree string) ([]treeEntry, error) {
	var result struct {
		Entries   []treeEntry `json:"tree"`
		Truncated bool        `json:"truncated"`
	}
	_, err := p.request(ctx, http.MethodGet, endpoint+"/git/trees/"+url.PathEscape(tree), nil, nil, &result)
	if err != nil {
		return nil, err
	}
	if result.Truncated {
		return nil, fmt.Errorf("github returned a truncated tree for %q", tree)
	}
	for _, entry := range result.Entries {
		if !validSegment(entry.Path) || !validSegment(entry.SHA) {
			return nil, fmt.Errorf("github returned an invalid entry for tree %q", tree)
		}
	}
	return result.Entries, nil
}

func (p *Provider) locate(ctx context.Context, endpoint, tree, path string) (treeEntry, error) {
	current := treeEntry{Type: "tree", Mode: "040000", SHA: tree}
	if path == "" {
		return current, nil
	}
	for component := range strings.SplitSeq(path, "/") {
		if current.Type != "tree" {
			return treeEntry{}, fs.ErrNotExist
		}
		entries, err := p.readTree(ctx, endpoint, current.SHA)
		if err != nil {
			return treeEntry{}, err
		}
		current = treeEntry{}
		for _, entry := range entries {
			if entry.Path == component {
				current = entry
				break
			}
		}
		if current.SHA == "" {
			return treeEntry{}, fs.ErrNotExist
		}
	}
	return current, nil
}

func (p *Provider) pinnedEntry(ctx context.Context, repo, commit, path string) (string, treeEntry, error) {
	if path != "" && !validPath(path) {
		return "", treeEntry{}, fs.ErrInvalid
	}
	endpoint, err := repoPath(repo)
	if err != nil {
		return "", treeEntry{}, err
	}
	root, err := p.commitTree(ctx, endpoint, commit)
	if err != nil {
		return "", treeEntry{}, err
	}
	entry, err := p.locate(ctx, endpoint, root, path)
	return endpoint, entry, err
}

func (p *Provider) directory(ctx context.Context, repo, commit, dir string) ([]treeEntry, error) {
	endpoint, entry, err := p.pinnedEntry(ctx, repo, commit, dir)
	if err != nil {
		return nil, err
	}
	if entry.Type != "tree" {
		return nil, fs.ErrNotExist
	}
	return p.readTree(ctx, endpoint, entry.SHA)
}

func (entry treeEntry) fileMode() fs.FileMode {
	switch entry.Mode {
	case "040000", "40000":
		return fs.ModeDir | 0o755
	case "100644":
		return 0o644
	case "100755":
		return 0o755
	case "120000":
		return fs.ModeSymlink | 0o777
	default:
		return fs.ModeIrregular
	}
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
	return p.listTree(ctx, repo, commit, dir, false)
}

func (p *Provider) listTree(ctx context.Context, repo, commit, dir string, forPublish bool) ([]scm.TreeEntry, error) {
	children, err := p.directory(ctx, repo, commit, dir)
	if err != nil {
		return nil, err
	}
	result := make([]scm.TreeEntry, 0, len(children))
	for _, child := range children {
		mode := child.fileMode()
		// Reads display unknown modes as irregular files. A new tree must
		// never encode one of those entries as a gitlink.
		if forPublish && mode == fs.ModeIrregular && child.Mode != "160000" {
			return nil, fmt.Errorf("unsupported Git tree mode %q for %q", child.Mode, child.Path)
		}
		result = append(result, scm.TreeEntry{Name: child.Path, Mode: mode, OID: child.SHA})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result, nil
}

func (p *Provider) ReadFile(ctx context.Context, repo, commit, path string) ([]byte, error) {
	endpoint, entry, err := p.pinnedEntry(ctx, repo, commit, path)
	if err != nil {
		return nil, err
	}
	if entry.Type == "tree" {
		return nil, fs.ErrNotExist
	}
	if entry.Type != "blob" {
		return nil, fmt.Errorf("github file %q has unsupported Git object type %q: %w", path, entry.Type, scm.ErrUnsupported)
	}
	return p.readBlob(ctx, endpoint, entry.SHA)
}

func (p *Provider) readBlob(ctx context.Context, endpoint, id string) ([]byte, error) {
	var blob struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	_, err := p.request(ctx, http.MethodGet, endpoint+"/git/blobs/"+url.PathEscape(id), nil, nil, &blob)
	if err != nil {
		return nil, err
	}
	if blob.Encoding != "base64" {
		return nil, fmt.Errorf("github blob %q has unsupported encoding %q", id, blob.Encoding)
	}
	return base64.StdEncoding.DecodeString(blob.Content)
}

// The Link header is used only as a pagination signal. Every page stays on the
// configured API endpoint and retains the original query.
func hasNext(header http.Header) bool {
	for _, link := range header.Values("Link") {
		for value := range strings.SplitSeq(link, ",") {
			if strings.HasSuffix(strings.TrimSpace(value), `rel="next"`) {
				return true
			}
		}
	}
	return false
}

func (p *Provider) Branches(ctx context.Context, repo string) ([]string, error) {
	endpoint, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	query := url.Values{"per_page": {"100"}}
	var branches []string
	for page := 1; ; page++ {
		query.Set("page", strconv.Itoa(page))
		var batch []struct {
			Name string `json:"name"`
		}
		header, err := p.request(ctx, http.MethodGet, endpoint+"/branches", query, nil, &batch)
		if err != nil {
			return nil, err
		}
		for _, branch := range batch {
			branches = append(branches, branch.Name)
		}
		if !hasNext(header) {
			sort.Strings(branches)
			return branches, nil
		}
	}
}

// Tags lists the repository's tags with the commits they point to, sorted by
// name. It skips tags whose names fail scm.ValidTagName.
func (p *Provider) Tags(ctx context.Context, repo string) ([]scm.Tag, error) {
	endpoint, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	query := url.Values{"per_page": {"100"}}
	var tags []scm.Tag
	for page := 1; ; page++ {
		query.Set("page", strconv.Itoa(page))
		var batch []struct {
			Name   string `json:"name"`
			Commit object `json:"commit"`
		}
		header, err := p.request(ctx, http.MethodGet, endpoint+"/tags", query, nil, &batch)
		if err != nil {
			return nil, err
		}
		for _, tag := range batch {
			if tag.Commit.SHA != "" && !validSegment(tag.Commit.SHA) {
				return nil, fmt.Errorf("github returned an invalid commit for tag %q", tag.Name)
			}
			if !scm.ValidTagName(tag.Name) {
				continue
			}
			tags = append(tags, scm.Tag{Name: tag.Name, Commit: tag.Commit.SHA})
		}
		if !hasNext(header) {
			sort.Slice(tags, func(i, j int) bool { return tags[i].Name < tags[j].Name })
			return tags, nil
		}
	}
}

func (p *Provider) Log(ctx context.Context, repo, commit string, limit int) ([]scm.Commit, error) {
	endpoint, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	if commit == "" || limit < 0 {
		return nil, fs.ErrInvalid
	}
	if limit == 0 {
		return nil, nil
	}
	query := url.Values{"sha": {commit}, "per_page": {strconv.Itoa(min(limit, 100))}}
	var commits []scm.Commit
	for page := 1; ; page++ {
		query.Set("page", strconv.Itoa(page))
		var batch []struct {
			object
			Commit struct {
				Message string         `json:"message"`
				Author  githttp.Person `json:"author"`
			} `json:"commit"`
			Parents []object `json:"parents"`
		}
		header, err := p.request(ctx, http.MethodGet, endpoint+"/commits", query, nil, &batch)
		if err != nil {
			return nil, err
		}
		for _, item := range batch {
			parents := make([]string, 0, len(item.Parents))
			for _, parent := range item.Parents {
				parents = append(parents, parent.SHA)
			}
			commits = append(commits, scm.Commit{ID: item.SHA, Message: item.Commit.Message, Parents: parents, Author: item.Commit.Author.Signature()})
			if len(commits) == limit {
				return commits, nil
			}
		}
		if !hasNext(header) {
			return commits, nil
		}
	}
}

// WithGitHTTP configures conditional publication for repo using its Smart HTTP
// clone URL and separately configured credentials. The GitHub API supplies
// the pinned tree metadata needed to build a commit without a checkout.
func (p *Provider) WithGitHTTP(repo string, config githttp.Config) error {
	if _, err := repoPath(repo); err != nil {
		return err
	}
	config.ListTree = func(ctx context.Context, commit, dir string) ([]githttp.TreeEntry, error) {
		return p.listTree(ctx, repo, commit, dir, true)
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
	p.mu.Lock()
	p.publishers[repo] = publisher
	p.mu.Unlock()
	return nil
}

func (p *Provider) PublishAuthor(repo string) (string, string, bool) {
	p.mu.RLock()
	publisher := p.publishers[repo]
	p.mu.RUnlock()
	if publisher == nil {
		return "", "", false
	}
	name, email := publisher.Author()
	return name, email, true
}

func (p *Provider) Publish(ctx context.Context, repo, branch, parent string, changes []scm.Change, message string) (string, error) {
	if _, err := repoPath(repo); err != nil {
		return "", err
	}
	p.mu.RLock()
	publisher := p.publishers[repo]
	p.mu.RUnlock()
	if publisher == nil {
		return "", fmt.Errorf("atomic GitHub publication requires Smart HTTP configuration for %q: %w", repo, scm.ErrUnsupported)
	}
	return publisher.Publish(ctx, branch, parent, changes, message)
}
