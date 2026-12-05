package gh

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

// Repo is an authorized repository and the forge that serves it.
type Repo struct {
	// Host is the forge web host, such as "github.com".
	Host  string
	Owner string
	Name  string
	Forge scm.Forge
	// MountRoot is the path of the mount when the repository is the current
	// directory's mount; Mount is its state. Both are empty for -R.
	MountRoot string
	Mount     *vfs.Mount
}

// FullName returns "OWNER/NAME", the form forge methods take.
func (r *Repo) FullName() string { return r.Owner + "/" + r.Name }

// URL returns the repository's web URL.
func (r *Repo) URL() string { return "https://" + r.Host + "/" + r.Owner + "/" + r.Name }

// Repo resolves the target repository: -R when given, otherwise the mount
// containing the current directory. It is cached for the invocation.
func (inv *Invocation) Repo(ctx context.Context) (*Repo, error) {
	if inv.repo != nil {
		return inv.repo, nil
	}
	var repo *Repo
	var err error
	if inv.repoSelector != "" {
		repo, err = inv.resolveSelector(ctx, inv.repoSelector)
	} else {
		repo, err = inv.currentRepo()
	}
	if err != nil {
		return nil, err
	}
	inv.repo = repo
	return repo, nil
}

// currentRepo returns the repository mounted at the current directory.
func (inv *Invocation) currentRepo() (*Repo, error) {
	fsys := inv.Call.FS
	root, mount, ok := fsys.MountFor(fsys.Abs("."))
	if !ok {
		return nil, errors.New("not inside a mounted repository; cd into a repository mount or pass -R OWNER/REPO")
	}
	forge, ok := scm.AsForge(fsys.Provider(mount.Provider))
	if !ok {
		return nil, fmt.Errorf("gh is unavailable for this mount: provider %q does not support GitHub operations", mount.Provider)
	}
	owner, name, ok := splitOwnerName(mount.Repository)
	if !ok {
		return nil, fmt.Errorf("gh is unavailable for this mount: repository %q is not OWNER/NAME", mount.Repository)
	}
	m := mount
	return &Repo{Host: forge.ForgeHost(), Owner: owner, Name: name, Forge: forge, MountRoot: root, Mount: &m}, nil
}

func splitOwnerName(repo string) (string, string, bool) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || !validName(owner) || !validName(name) {
		return "", "", false
	}
	return owner, name, true
}

// validName accepts GitHub owner and repository names.
func validName(s string) bool {
	if s == "" || s == "." || s == ".." || len(s) > 100 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

// validHost accepts DNS names with an optional port.
func validHost(host string) bool {
	name, port, hasPort := strings.Cut(host, ":")
	if hasPort {
		if n, err := strconv.Atoi(port); err != nil || n <= 0 || n > 65535 {
			return false
		}
	}
	if name == "" || len(name) > 253 {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// ParseRepoSelector parses OWNER/REPO, HOST/OWNER/REPO or a repository URL
// (https://HOST/OWNER/REPO, optionally ending in .git or followed by a
// path). An empty host means the default host.
func ParseRepoSelector(selector string) (host, owner, name string, err error) {
	s := selector
	if strings.Contains(s, "://") {
		u, perr := url.Parse(s)
		if perr != nil || (u.Scheme != "https" && u.Scheme != "http" && u.Scheme != "ssh" && u.Scheme != "git") || u.Host == "" {
			return "", "", "", fmt.Errorf("invalid repository URL %q", selector)
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) < 2 {
			return "", "", "", fmt.Errorf("invalid repository URL %q", selector)
		}
		host, owner, name = u.Hostname(), parts[0], strings.TrimSuffix(parts[1], ".git")
	} else if rest, ok := strings.CutPrefix(s, "git@"); ok {
		h, p, ok := strings.Cut(rest, ":")
		parts := strings.Split(strings.TrimSuffix(p, ".git"), "/")
		if !ok || len(parts) != 2 {
			return "", "", "", fmt.Errorf("invalid repository %q", selector)
		}
		host, owner, name = h, parts[0], parts[1]
	} else {
		parts := strings.Split(s, "/")
		switch len(parts) {
		case 2:
			owner, name = parts[0], parts[1]
		case 3:
			host, owner, name = parts[0], parts[1], parts[2]
		default:
			return "", "", "", fmt.Errorf("expected the \"[HOST/]OWNER/REPO\" format, got %q", selector)
		}
	}
	if !validName(owner) || !validName(name) || (host != "" && !validHost(host)) {
		return "", "", "", fmt.Errorf("expected the \"[HOST/]OWNER/REPO\" format, got %q", selector)
	}
	return strings.ToLower(host), owner, name, nil
}

// resolveSelector authorizes and resolves a -R or URL selector. Mounted
// repositories are authorized; others only when the host's Authorize
// callback allows them. The forge is the provider of a mount on the same
// host, preferring the current directory's mount.
func (inv *Invocation) resolveSelector(ctx context.Context, selector string) (*Repo, error) {
	host, owner, name, err := ParseRepoSelector(selector)
	if err != nil {
		return nil, err
	}
	candidates := inv.forgeMounts()
	if len(candidates) == 0 {
		return nil, errors.New("gh is unavailable: no mounted repository is served by a GitHub provider")
	}
	if host == "" {
		host = candidates[0].Host
	}
	full := owner + "/" + name
	var forge scm.Forge
	for _, c := range candidates {
		if !strings.EqualFold(c.Host, host) {
			continue
		}
		if forge == nil {
			forge = c.Forge
		}
		if strings.EqualFold(c.FullName(), full) {
			// A mounted repository uses its own mount's provider.
			return &Repo{Host: c.Host, Owner: c.Owner, Name: c.Name, Forge: c.Forge}, nil
		}
	}
	if forge == nil {
		return nil, fmt.Errorf("repository %s/%s is not authorized for this session: no mount is served by %s", host, full, host)
	}
	if inv.Config.Authorize == nil || !inv.Config.Authorize(ctx, forge.ForgeHost(), full) {
		return nil, fmt.Errorf("repository %s/%s is not authorized for this session; gh can use mounted repositories and those the host allows", host, full)
	}
	return &Repo{Host: forge.ForgeHost(), Owner: owner, Name: name, Forge: forge}, nil
}

// forgeMounts lists mounted forge repositories, the current directory's
// mount first and the rest by path.
func (inv *Invocation) forgeMounts() []*Repo {
	fsys := inv.Call.FS
	var repos []*Repo
	current, _, inMount := fsys.MountFor(fsys.Abs("."))
	roots := make([]string, 0, len(fsys.State.Mounts))
	for root := range fsys.State.Mounts {
		roots = append(roots, root)
	}
	slices.Sort(roots)
	if inMount {
		roots = slices.DeleteFunc(roots, func(r string) bool { return r == current })
		roots = append([]string{current}, roots...)
	}
	for _, root := range roots {
		mount := fsys.State.Mounts[root]
		forge, ok := scm.AsForge(fsys.Provider(mount.Provider))
		if !ok {
			continue
		}
		owner, name, ok := splitOwnerName(mount.Repository)
		if !ok {
			continue
		}
		m := mount
		repos = append(repos, &Repo{Host: forge.ForgeHost(), Owner: owner, Name: name, Forge: forge, MountRoot: root, Mount: &m})
	}
	return repos
}

// Selector is a parsed pull request or issue argument.
type Selector struct {
	// Number is set for "123", "#123" and URLs.
	Number int
	// Branch is set for other arguments, which name a head branch
	// ("branch" or "OWNER:branch"; HeadOwner holds OWNER).
	Branch    string
	HeadOwner string
	// Repo is the resolved repository: from a URL argument, else -R or the
	// current mount.
	Repo *Repo
}

// ParseSelector resolves a "<number> | <url> | <branch>" argument. kind is
// "pull" or "issues", the URL path element that must follow the repository.
// allowBranch rejects branch names when false. A URL selects (and must
// authorize) its repository, overriding -R as in gh.
func (inv *Invocation) ParseSelector(ctx context.Context, arg, kind string, allowBranch bool) (*Selector, error) {
	if n, ok := parseNumber(arg); ok {
		repo, err := inv.Repo(ctx)
		if err != nil {
			return nil, err
		}
		return &Selector{Number: n, Repo: repo}, nil
	}
	if strings.HasPrefix(arg, "https://") || strings.HasPrefix(arg, "http://") {
		u, err := url.Parse(arg)
		if err != nil {
			return nil, fmt.Errorf("invalid URL: %q", arg)
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		kinds := []string{kind}
		if kind == "issues" {
			kinds = append(kinds, "pull") // gh issue view accepts pull request URLs
		}
		if len(parts) < 4 || !slices.Contains(kinds, parts[2]) {
			return nil, fmt.Errorf("invalid URL: %q", arg)
		}
		n, ok := parseNumber(parts[3])
		if !ok {
			return nil, fmt.Errorf("invalid URL: %q", arg)
		}
		repo, err := inv.resolveSelector(ctx, u.Scheme+"://"+u.Host+"/"+parts[0]+"/"+parts[1])
		if err != nil {
			return nil, err
		}
		inv.repo = repo
		return &Selector{Number: n, Repo: repo}, nil
	}
	if !allowBranch || arg == "" || strings.HasPrefix(arg, "-") {
		return nil, fmt.Errorf("invalid number: %s", arg)
	}
	repo, err := inv.Repo(ctx)
	if err != nil {
		return nil, err
	}
	sel := &Selector{Branch: arg, Repo: repo}
	if owner, branch, ok := strings.Cut(arg, ":"); ok {
		sel.HeadOwner, sel.Branch = owner, branch
	}
	return sel, nil
}

func parseNumber(s string) (int, bool) {
	s = strings.TrimPrefix(s, "#")
	if s == "" || len(s) > 10 {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// CurrentBranch returns the current mount's branch, as gh uses the
// checked-out branch. It fails when -R names another repository.
func (inv *Invocation) CurrentBranch(ctx context.Context) (string, error) {
	repo, err := inv.Repo(ctx)
	if err != nil {
		return "", err
	}
	if repo.Mount == nil || repo.Mount.Branch == "" {
		return "", errors.New("could not determine the current branch; pass a pull request number, URL or branch")
	}
	return repo.Mount.Branch, nil
}
