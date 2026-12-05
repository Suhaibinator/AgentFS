package gh

// Owner: G3 (issue + repo). gh repo view. The repository argument is
// resolved with inv.ResolveRepo (authorization included); without one the
// current mount is used.
//
// Flags, help text and the non-terminal output port GitHub CLI v2.106.1
// (MIT License, Copyright (c) 2019 GitHub Inc., github.com/cli/cli
// pkg/cmd/repo/view and api/query_builder.go). The README sanitizer ports
// go-gh v2.17.1's asciisanitizer (MIT License, Copyright (c) 2021 GitHub
// Inc., github.com/cli/go-gh pkg/asciisanitizer).

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/Suhaibinator/AgentFS/scm"
)

// repoFields are gh's repo view --json fields (api.RepositoryFields).
var repoFields = []string{
	"id", "name", "nameWithOwner", "owner", "parent", "templateRepository", "description",
	"homepageUrl", "openGraphImageUrl", "usesCustomOpenGraphImage", "url", "sshUrl", "mirrorUrl",
	"securityPolicyUrl", "createdAt", "pushedAt", "updatedAt", "archivedAt", "isBlankIssuesEnabled",
	"isSecurityPolicyEnabled", "hasIssuesEnabled", "hasProjectsEnabled", "hasWikiEnabled",
	"hasDiscussionsEnabled", "mergeCommitAllowed", "squashMergeAllowed", "rebaseMergeAllowed",
	"forkCount", "stargazerCount", "watchers", "issues", "pullRequests", "codeOfConduct",
	"contactLinks", "defaultBranchRef", "deleteBranchOnMerge", "diskUsage", "fundingLinks",
	"isArchived", "isEmpty", "isFork", "isInOrganization", "isMirror", "isPrivate", "visibility",
	"isTemplate", "isUserConfigurationRepository", "licenseInfo", "viewerCanAdminister",
	"viewerDefaultCommitEmail", "viewerDefaultMergeMethod", "viewerHasStarred", "viewerPermission",
	"viewerPossibleCommitEmails", "viewerSubscription", "repositoryTopics", "primaryLanguage",
	"languages", "issueTemplates", "pullRequestTemplates", "labels", "milestones", "latestRelease",
	"assignableUsers", "mentionableUsers", "projects", "projectsV2",
}

func init() {
	AddCommand(Spec{
		Path: "repo view", Use: "[<repository>]", Short: "View a repository",
		Long: issueDoc(`
			Display the description and the README of a GitHub repository.

			With no argument, the repository for the current directory is displayed.
			A repository argument must be mounted in the session or allowed by the host.

			With --branch, view a specific branch of the repository.
		`),
		Access: Read, JSONFields: repoFields, WebFlag: true, Args: MaxArgs(1),
		Setup: setupRepoView,
	})
}

func setupRepoView(f *FlagSet) Runner {
	var branch string
	f.String(&branch, "branch", "b", "", "View a specific branch of the repository")
	return func(ctx context.Context, inv *Invocation, args []string) error {
		repo, err := repoViewTarget(ctx, inv, args)
		if err != nil {
			return err
		}
		viewer, err := Capability[scm.RepositoryViewer](inv, repo)
		if err != nil {
			return err
		}
		var fields []string
		if inv.Exporter != nil {
			fields = inv.Exporter.Fields()
		}
		info, err := viewer.RepositoryView(ctx, repo.FullName(), fields)
		if err != nil {
			return err
		}
		if inv.Exporter != nil {
			return inv.Exporter.Write(ctx, info)
		}
		readme, err := viewer.Readme(ctx, repo.FullName(), branch)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		w := NewRawFields(inv.Stdout)
		w.Field("name", repo.FullName())
		w.Field("description", info.Description)
		if err := w.Err(); err != nil || readme == nil {
			return err
		}
		content := readme.Content
		if limit := inv.MaxOutput(); int64(len(content)) > limit {
			return fmt.Errorf("README exceeds %d bytes", limit)
		}
		_, err = fmt.Fprintf(inv.Stdout, "--\n%s\n", sanitizeControl(content))
		return err
	}
}

// repoViewTarget resolves gh repo view's repository: the argument (a bare
// NAME means the viewer's repository, as in gh) or the current mount.
func repoViewTarget(ctx context.Context, inv *Invocation, args []string) (*Repo, error) {
	if len(args) == 0 {
		return inv.Repo(ctx)
	}
	selector := args[0]
	if !strings.Contains(selector, "/") {
		mounts := inv.forgeMounts()
		if len(mounts) == 0 {
			return nil, errors.New("gh is unavailable: no mounted repository is served by a GitHub provider")
		}
		viewer, err := mounts[0].Forge.Viewer(ctx)
		if err != nil {
			return nil, err
		}
		selector = viewer.Login + "/" + selector
	}
	if _, _, _, err := ParseRepoSelector(selector); err != nil {
		return nil, fmt.Errorf("argument error: %w", err)
	}
	return inv.ResolveRepo(ctx, selector)
}

// sanitizeControl replaces C0 and C1 control characters other than tab,
// newline, vertical tab and carriage return with caret notation, as gh does
// for READMEs so they cannot drive a terminal.
func sanitizeControl(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r < 0x20 && r != '\t' && r != '\n' && r != '\v' && r != '\r':
			b.WriteString(caretNotation(byte(r)))
		case r >= 0x80 && r <= 0x9f:
			b.WriteString(caretNotation(byte(r - 0x80)))
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func caretNotation(c byte) string {
	if c == 0x1c {
		return `^\\`
	}
	return "^" + string(rune('@'+c))
}
