package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Suhaibinator/AgentFS/internal/searchscope"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/githttp"
	"github.com/Suhaibinator/AgentFS/scm/github"
	"github.com/Suhaibinator/AgentFS/scm/snapshot"
	"github.com/Suhaibinator/AgentFS/vfs"
)

const (
	// gitHubProviderName names the provider that serves GitHub mounts.
	gitHubProviderName = "github"
	// gitHubPrefix marks a GitHub source, github:OWNER/REPO[@REF], in the
	// remote file. Host directories are absolute paths, so they never
	// start with it.
	gitHubPrefix = "github:"
	// The GitHub provider caches pinned files and directories, and whole
	// repository archives for recursive searches, in memory.
	gitHubObjectCacheBytes  = 64 << 20
	gitHubArchiveCacheBytes = 256 << 20
	gitHubArchiveMaxBytes   = 128 << 20
	// tokenCommandTimeout bounds gh auth token.
	tokenCommandTimeout = 5 * time.Second
)

var gitHubRepoPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// parseGitHubRepo checks OWNER/REPO[@REF] and returns its parts.
func parseGitHubRepo(value string) (repo, ref string, err error) {
	repo, ref, hasRef := strings.Cut(value, "@")
	if !gitHubRepoPattern.MatchString(repo) || strings.Contains(repo, "..") || strings.HasPrefix(repo, ".") {
		return "", "", fmt.Errorf("%q is not a GitHub repository; want OWNER/REPO[@REF]", value)
	}
	if hasRef && !scm.ValidTagName(ref) {
		return "", "", fmt.Errorf("%q is not a valid branch, tag or commit in %s", ref, value)
	}
	return repo, ref, nil
}

// gitHubSource returns the repository and ref of a github: source.
func gitHubSource(source string) (repo, ref string, ok bool) {
	rest, ok := strings.CutPrefix(source, gitHubPrefix)
	if !ok {
		return "", "", false
	}
	repo, ref, err := parseGitHubRepo(rest)
	return repo, ref, err == nil
}

// describeSource names a mount's source for people: a host directory, or a
// GitHub repository with its ref.
func describeSource(source string) string {
	if rest, ok := strings.CutPrefix(source, gitHubPrefix); ok {
		return "github.com/" + rest
	}
	return source
}

// gitHubToken returns a GitHub token from GITHUB_TOKEN, GH_TOKEN or gh auth
// token, or "" when none is found. It never reports the token's value.
func gitHubToken(ctx context.Context) string {
	for _, name := range []string{"GITHUB_TOKEN", "GH_TOKEN"} {
		if token := strings.TrimSpace(os.Getenv(name)); token != "" {
			return token
		}
	}
	gh, err := exec.LookPath("gh")
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, tokenCommandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, gh, "auth", "token")
	var stdout bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, &stdout, nil
	if cmd.Run() != nil {
		return ""
	}
	token := strings.TrimSpace(stdout.String())
	if strings.ContainsAny(token, " \t\r\n") {
		return ""
	}
	return token
}

// gitHubConn is a connection to GitHub: a provider that reads repositories
// and implements scm.Forge for gh, an optional archive fetcher for
// recursive searches, and a way to allow pushes to one repository.
type gitHubConn struct {
	provider     scm.Provider
	fetchArchive func(ctx context.Context, repo, commit string) (snapshot.Archive, error)
	enableWrites func(ctx context.Context, repo string) error
}

// connectGitHub connects to github.com with token, or anonymously when it is
// empty. Tests replace it to use a fake GitHub.
var connectGitHub = func(token string) (*gitHubConn, error) {
	p, err := github.New("", token, nil)
	if err != nil {
		return nil, err
	}
	if err := p.WithActionsLogs(github.LogConfig{}); err != nil {
		return nil, err
	}
	if err := p.WithArchiveDownloads(github.ArchiveConfig{}); err != nil {
		return nil, err
	}
	enable := func(ctx context.Context, repo string) error {
		if token == "" {
			return errors.New("pushing to GitHub needs a token. Set GITHUB_TOKEN or run gh auth login")
		}
		viewer, err := p.Viewer(ctx)
		if err != nil {
			return err
		}
		name, email := viewer.Name, viewer.Login+"@users.noreply.github.com"
		if name == "" {
			name = viewer.Login
		}
		if viewer.DatabaseID != 0 {
			email = fmt.Sprintf("%d+%s", viewer.DatabaseID, email)
		}
		return p.WithGitHTTP(repo, githttp.Config{
			CloneURL:    "https://github.com/" + repo + ".git",
			Client:      &http.Client{Transport: gitAuth{token: token, prefix: "/" + repo + ".git/"}},
			AuthorName:  name,
			AuthorEmail: email,
		})
	}
	return &gitHubConn{provider: p, fetchArchive: p.FetchArchive, enableWrites: enable}, nil
}

// gitAuth sends the token only to one repository's Smart HTTP endpoints on
// github.com.
type gitAuth struct{ token, prefix string }

func (a gitAuth) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" || req.URL.Host != "github.com" || req.URL.User != nil {
		return nil, errors.New("refusing to send GitHub credentials outside github.com")
	}
	switch strings.TrimPrefix(req.URL.Path, a.prefix) {
	case "info/refs", "git-upload-pack", "git-receive-pack":
	default:
		return nil, errors.New("refusing to send GitHub credentials outside the repository's Git endpoints")
	}
	req = req.Clone(req.Context())
	req.SetBasicAuth("x-access-token", a.token)
	return http.DefaultTransport.RoundTrip(req)
}

// gitHubRemote serves GitHub mounts through caches, and refuses git push
// unless the session allows writes.
type gitHubRemote struct {
	scm.Provider
	allowWrites bool
	enable      func(ctx context.Context, repo string) error

	mu      sync.Mutex
	enabled map[string]bool
}

// newGitHubRemote wires conn the way a host does: an object cache under a
// snapshot wrapper that loads whole archives for recursive searches.
// Operational fallback reasons do not belong in command stderr.
func newGitHubRemote(conn *gitHubConn, allowWrites bool) *gitHubRemote {
	anyone := func(context.Context, string) error { return nil }
	provider := scm.NewCache(conn.provider, gitHubObjectCacheBytes, anyone)
	if conn.fetchArchive != nil {
		provider = snapshot.New(provider, snapshot.Config{
			FetchArchive: conn.fetchArchive, Authorize: anyone,
			MaxCacheBytes: gitHubArchiveCacheBytes, MaxUncompressedBytes: gitHubArchiveMaxBytes,
		})
	}
	return &gitHubRemote{Provider: provider, allowWrites: allowWrites, enable: conn.enableWrites, enabled: make(map[string]bool)}
}

func (g *gitHubRemote) Publish(ctx context.Context, repo, branch, parent string, changes []scm.Change, message string) (string, error) {
	if !g.allowWrites {
		return "", fmt.Errorf("github.com/%s is mounted read-only. Your commits stay in the workspace; run agentfs-shell with --allow-writes to push them to GitHub", repo)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.enabled[repo] && g.enable != nil {
		if err := g.enable(ctx, repo); err != nil {
			return "", err
		}
	}
	g.enabled[repo] = true
	return g.Provider.Publish(ctx, repo, branch, parent, changes, message)
}

func (g *gitHubRemote) Forge() (scm.Forge, bool) { return scm.AsForge(g.Provider) }

func (g *gitHubRemote) Tags(ctx context.Context, repo string) ([]scm.Tag, error) {
	return scm.ListTags(ctx, g.Provider, repo)
}

func (g *gitHubRemote) ListTree(ctx context.Context, repo, commit, dir string) ([]scm.TreeEntry, error) {
	return scm.ListTree(ctx, g.Provider, repo, commit, dir)
}

func (g *gitHubRemote) LookupEntry(ctx context.Context, repo, commit, dir, name string) (scm.Entry, bool, error) {
	return scm.LookupEntry(ctx, g.Provider, repo, commit, dir, name)
}

func (g *gitHubRemote) PrepareSearch(ctx context.Context, repo, commit string) error {
	if preparer, ok := g.Provider.(scm.SearchPreparer); ok {
		return preparer.PrepareSearch(ctx, repo, commit)
	}
	return nil
}

func (g *gitHubRemote) ReadFileForSearch(ctx context.Context, repo, commit, name string, literal searchscope.Literal) ([]byte, error) {
	if reader, ok := g.Provider.(searchscope.FileReader); ok {
		return reader.ReadFileForSearch(ctx, repo, commit, name, literal)
	}
	return g.Provider.ReadFile(ctx, repo, commit, name)
}

func (g *gitHubRemote) PublishAuthor(repo string) (string, string, bool) {
	if authors, ok := g.Provider.(scm.AuthorProvider); ok {
		return authors.PublishAuthor(repo)
	}
	return "", "", false
}

// gitHub connects to GitHub the first time the session needs it.
func (w *workspace) gitHub(ctx context.Context) (*gitHubRemote, error) {
	if w.github != nil {
		return w.github, nil
	}
	token := gitHubToken(ctx)
	if token == "" {
		if w.allowWrites {
			return nil, errors.New("--allow-writes needs a GitHub token. Set GITHUB_TOKEN or run gh auth login")
		}
		fmt.Fprintln(w.notes, "agentfs-shell: no GitHub token found, so GitHub mounts use anonymous access, which GitHub limits to 60 requests an hour, and most gh commands fail. Set GITHUB_TOKEN or run gh auth login")
	}
	conn, err := connectGitHub(token)
	if err != nil {
		return nil, fmt.Errorf("connecting to GitHub: %w", err)
	}
	w.github = newGitHubRemote(conn, w.allowWrites)
	return w.github, nil
}

// mountGitHub mounts the repository of a github: source at p in state, at
// its ref: a branch, a tag or a commit, or by default the default branch.
func (w *workspace) mountGitHub(ctx context.Context, state *vfs.State, p, source string) error {
	repo, ref, ok := gitHubSource(source)
	if !ok {
		return fmt.Errorf("mount %s: %q is not a GitHub source", p, source)
	}
	g, err := w.gitHub(ctx)
	if err != nil {
		return err
	}
	fail := func(err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			err = errors.New("not found. Check the name, and for a private repository, set GITHUB_TOKEN or run gh auth login")
		}
		return fmt.Errorf("mount %s: github.com/%s: %w", p, repo, err)
	}
	if ref == "" {
		forge, ok := g.Forge()
		if !ok {
			return fail(errors.New("the provider cannot find the default branch"))
		}
		info, err := forge.Repository(ctx, repo, []string{"defaultBranchRef"})
		if err != nil {
			return fail(err)
		}
		ref = info.DefaultBranchRef.Name
	}
	m := vfs.Mount{Provider: gitHubProviderName, Repository: repo}
	if id, err := g.Resolve(ctx, repo, "refs/heads/"+ref); err == nil {
		m.Commit, m.Branch = id, ref
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fail(err)
	} else if id, err := g.Resolve(ctx, repo, "refs/tags/"+ref); err == nil {
		m.Commit, m.DetachedAt = id, ref
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fail(err)
	} else if id, err := g.Resolve(ctx, repo, strings.ToLower(ref)); err == nil && strings.HasPrefix(id, strings.ToLower(ref)) {
		m.Commit = id
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fail(err)
	} else {
		return fail(fmt.Errorf("no branch, tag or commit %q", ref))
	}
	state.Mounts[p] = m
	return nil
}

// gitHubRepos lists the GitHub repositories that state mounts.
func gitHubRepos(state *vfs.State) []string {
	var repos []string
	for _, m := range state.Mounts {
		if m.Provider == gitHubProviderName && !slices.Contains(repos, m.Repository) {
			repos = append(repos, m.Repository)
		}
	}
	slices.Sort(repos)
	return repos
}
