package github

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"strings"

	"github.com/Suhaibinator/AgentFS/internal/ratelimit"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/internal/rest"
	"github.com/Suhaibinator/AgentFS/scm/snapshot"
)

// ArchiveConfig configures downloads from GitHub's repository tarball endpoint.
type ArchiveConfig struct {
	// RedirectOrigin is an additional trusted HTTPS origin for downloads, such
	// as an Enterprise archive server. Omit any URL path, query or fragment.
	// The API origin is allowed, as is codeload.github.com for api.github.com.
	RedirectOrigin string
	// DownloadClient optionally supplies a transport and timeout for the archive
	// request. Use an unauthenticated transport, including for GitHub Apps.
	// Cookies and automatic redirects are disabled. A 429, or a 503 with
	// Retry-After, from the download host is waited out by asking the API
	// for a fresh redirect, because the signed URL expires in minutes.
	DownloadClient *http.Client
}

type archiveDownloads struct {
	client *http.Client
	origin string
}

// WithArchiveDownloads enables FetchArchive for callers using snapshot.Config.
// GitHub's authenticated API endpoint must use HTTPS.
func (p *Provider) WithArchiveDownloads(config ArchiveConfig) error {
	api, err := p.client.Endpoint("/")
	if err != nil || archiveOrigin(api) == "" {
		return errors.New("GitHub archives require an HTTPS API URL")
	}
	var origin string
	if config.RedirectOrigin != "" {
		u, err := url.Parse(config.RedirectOrigin)
		if err != nil || archiveOrigin(u) == "" || (u.EscapedPath() != "" && u.EscapedPath() != "/") ||
			u.RawQuery != "" || u.ForceQuery || strings.Contains(config.RedirectOrigin, "#") {
			return errors.New("invalid GitHub archive redirect origin")
		}
		origin = archiveOrigin(u)
	}
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if config.DownloadClient != nil {
		client.Transport = config.DownloadClient.Transport
		client.Timeout = config.DownloadClient.Timeout
	}
	client = ratelimit.Wrap(client, ratelimit.Options{Policy: ratelimit.Generic, FailFast: true})
	p.mu.Lock()
	p.archives = &archiveDownloads{client: client, origin: origin}
	p.mu.Unlock()
	return nil
}

// FetchArchive opens a tarball for a full commit ID and obtains its root tree
// ID from GitHub's independent Git commit endpoint. The caller closes Body.
//
// GitHub's tarball differs from the commit's tree at a submodule, which it
// holds as an empty directory, at paths with the export-ignore attribute,
// which it leaves out, and at files with the export-subst, ident or eol
// attributes, which it rewrites. The archive therefore comes with readers
// for the commit's tree and blob objects. The snapshot checks whatever they
// return against the object ID it asked for.
func (p *Provider) FetchArchive(ctx context.Context, repo, commit string) (snapshot.Archive, error) {
	p.mu.RLock()
	config := p.archives
	p.mu.RUnlock()
	if config == nil {
		return snapshot.Archive{}, scm.ErrUnsupported
	}
	if !archiveOID(commit) {
		return snapshot.Archive{}, fs.ErrInvalid
	}
	endpoint, err := repoPath(repo)
	if err != nil {
		return snapshot.Archive{}, err
	}
	var pinned struct {
		object
		Tree object `json:"tree"`
	}
	_, err = p.request(ctx, http.MethodGet, endpoint+"/git/commits/"+commit, nil, nil, &pinned)
	if err != nil {
		return snapshot.Archive{}, err
	}
	if !strings.EqualFold(commit, pinned.SHA) || !archiveOID(pinned.Tree.SHA) {
		return snapshot.Archive{}, errors.New("GitHub returned invalid archive commit metadata")
	}
	path := endpoint + "/tarball/" + commit
	source, err := p.client.Endpoint(path)
	if err != nil {
		return snapshot.Archive{}, err
	}
	// A rate-limited download is retried with a new redirect: the old
	// signed URL may have expired during the wait.
	var response *http.Response
	err = ratelimit.Retry(ctx, func() error {
		header, err := p.request(ctx, http.MethodGet, path, nil, nil, nil)
		if rest.Status(err) != http.StatusFound {
			if err == nil {
				err = errors.New("GitHub archive API did not redirect")
			}
			return err
		}
		location := header.Get("Location")
		destination, err := source.Parse(location)
		if location == "" || err != nil || !config.allows(source, destination) {
			return errors.New("GitHub archive API redirected outside the trusted origins")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, destination.String(), nil)
		if err != nil {
			return errors.New("could not create GitHub archive request")
		}
		req.Header.Set("Accept-Encoding", "identity")
		response, err = config.client.Do(req)
		if err != nil {
			if limit, ok := ratelimit.AsError(err); ok {
				return limit
			}
			// Download URLs can include private, short-lived credentials.
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return errors.New("GitHub archive download failed")
		}
		if response.StatusCode != http.StatusOK {
			response.Body.Close()
			return fmt.Errorf("GitHub archive download returned HTTP %d", response.StatusCode)
		}
		return nil
	})
	if err != nil {
		return snapshot.Archive{}, err
	}
	return snapshot.Archive{
		Body: response.Body, TreeID: pinned.Tree.SHA, StripTopLevel: true,
		ReadTree: func(ctx context.Context, id string) ([]snapshot.TreeEntry, error) {
			return p.archiveTree(ctx, endpoint, id, false)
		},
		ReadTreeRecursive: func(ctx context.Context, id string) ([]snapshot.TreeEntry, error) {
			return p.archiveTree(ctx, endpoint, id, true)
		},
		ReadBlob: func(ctx context.Context, id string) ([]byte, error) {
			if !archiveOID(id) {
				return nil, fs.ErrInvalid
			}
			return p.readBlob(ctx, endpoint, id)
		},
	}, nil
}

// archiveTree reads the Git tree object id for the snapshot: its own
// entries, or with recursive the entries of every tree below it by path, in
// one request. GitHub cuts a recursive listing short at 100,000 entries or
// 7 MB and says so. The snapshot gets the part that came, since it reads the
// directories that the part does not cover one by one.
func (p *Provider) archiveTree(ctx context.Context, endpoint, id string, recursive bool) ([]snapshot.TreeEntry, error) {
	if !archiveOID(id) {
		return nil, fs.ErrInvalid
	}
	var entries []treeEntry
	if recursive {
		var result struct {
			Entries []treeEntry `json:"tree"`
		}
		_, err := p.request(ctx, http.MethodGet, endpoint+"/git/trees/"+id, url.Values{"recursive": {"1"}}, nil, &result)
		if err != nil {
			return nil, err
		}
		entries = result.Entries
	} else {
		var err error
		if entries, err = p.readTree(ctx, endpoint, id); err != nil {
			return nil, err
		}
	}
	listed := make([]snapshot.TreeEntry, len(entries))
	for i, entry := range entries {
		listed[i] = snapshot.TreeEntry{Name: entry.Path, Mode: entry.Mode, ID: entry.SHA}
	}
	return listed, nil
}

func (c *archiveDownloads) allows(source, destination *url.URL) bool {
	origin := archiveOrigin(destination)
	if origin == "" || destination.Fragment != "" {
		return false
	}
	sourceOrigin := archiveOrigin(source)
	return origin == sourceOrigin || origin == c.origin ||
		(sourceOrigin == "api.github.com" && origin == "codeload.github.com")
}

func archiveOrigin(u *url.URL) string {
	if u == nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Hostname() == "" {
		return ""
	}
	if u.Port() == "443" {
		return strings.ToLower(strings.TrimSuffix(u.Host, ":443"))
	}
	return strings.ToLower(u.Host)
}

func archiveOID(value string) bool {
	if len(value) != 40 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
