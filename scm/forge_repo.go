package scm

import (
	"context"
	"time"
)

// Repository is repository metadata in the shape of gh repo view --json
// (GitHub CLI v2.106.1, MIT License, Copyright (c) 2019 GitHub Inc.,
// github.com/cli/cli api/queries_repo.go and api/export_repo.go). Fields
// that were not requested may be zero.
// Owner: group G3 (gh repo view) extends this type with further gh fields.
type Repository struct {
	ID               string         `json:"id"`
	Name             string         `json:"name"`
	NameWithOwner    string         `json:"nameWithOwner"`
	Owner            RepositoryUser `json:"owner"`
	Description      string         `json:"description"`
	URL              string         `json:"url"`
	HomepageURL      string         `json:"homepageUrl"`
	IsPrivate        bool           `json:"isPrivate"`
	IsArchived       bool           `json:"isArchived"`
	IsFork           bool           `json:"isFork"`
	Visibility       string         `json:"visibility"`
	DefaultBranchRef BranchRef      `json:"defaultBranchRef"`
	// Parent is the upstream repository of a fork.
	Parent           *RepositoryUserRef `json:"parent"`
	ViewerPermission string             `json:"viewerPermission"`
	CreatedAt        time.Time          `json:"createdAt"`
	UpdatedAt        time.Time          `json:"updatedAt"`
	PushedAt         *time.Time         `json:"pushedAt"`
	StargazerCount   int                `json:"stargazerCount"`
	ForkCount        int                `json:"forkCount"`
	// Readme is the default branch README in Markdown, when requested.
	Readme string `json:"-"`
	// MergeMethods lists the allowed merge methods (merge, squash, rebase).
	MergeMethods []string `json:"-"`

	// The remaining fields are filled by RepositoryViewer.RepositoryView
	// when requested.
	TemplateRepository            *RepositoryUserRef        `json:"templateRepository"`
	OpenGraphImageURL             string                    `json:"openGraphImageUrl"`
	UsesCustomOpenGraphImage      bool                      `json:"usesCustomOpenGraphImage"`
	SSHURL                        string                    `json:"sshUrl"`
	MirrorURL                     string                    `json:"mirrorUrl"`
	SecurityPolicyURL             string                    `json:"securityPolicyUrl"`
	ArchivedAt                    *time.Time                `json:"archivedAt"`
	IsBlankIssuesEnabled          bool                      `json:"isBlankIssuesEnabled"`
	IsSecurityPolicyEnabled       bool                      `json:"isSecurityPolicyEnabled"`
	HasIssuesEnabled              bool                      `json:"hasIssuesEnabled"`
	HasProjectsEnabled            bool                      `json:"hasProjectsEnabled"`
	HasWikiEnabled                bool                      `json:"hasWikiEnabled"`
	HasDiscussionsEnabled         bool                      `json:"hasDiscussionsEnabled"`
	MergeCommitAllowed            bool                      `json:"mergeCommitAllowed"`
	SquashMergeAllowed            bool                      `json:"squashMergeAllowed"`
	RebaseMergeAllowed            bool                      `json:"rebaseMergeAllowed"`
	Watchers                      RepositoryCount           `json:"watchers"`
	Issues                        RepositoryCount           `json:"issues"`
	PullRequests                  RepositoryCount           `json:"pullRequests"`
	CodeOfConduct                 *RepositoryCodeOfConduct  `json:"codeOfConduct"`
	ContactLinks                  []RepositoryContactLink   `json:"contactLinks"`
	DeleteBranchOnMerge           bool                      `json:"deleteBranchOnMerge"`
	DiskUsage                     int                       `json:"diskUsage"`
	FundingLinks                  []RepositoryFundingLink   `json:"fundingLinks"`
	IsEmpty                       bool                      `json:"isEmpty"`
	IsInOrganization              bool                      `json:"isInOrganization"`
	IsMirror                      bool                      `json:"isMirror"`
	IsTemplate                    bool                      `json:"isTemplate"`
	IsUserConfigurationRepository bool                      `json:"isUserConfigurationRepository"`
	LicenseInfo                   *RepositoryLicense        `json:"licenseInfo"`
	ViewerCanAdminister           bool                      `json:"viewerCanAdminister"`
	ViewerDefaultCommitEmail      string                    `json:"viewerDefaultCommitEmail"`
	ViewerDefaultMergeMethod      string                    `json:"viewerDefaultMergeMethod"`
	ViewerHasStarred              bool                      `json:"viewerHasStarred"`
	ViewerPossibleCommitEmails    []string                  `json:"viewerPossibleCommitEmails"`
	ViewerSubscription            string                    `json:"viewerSubscription"`
	RepositoryTopics              []RepositoryTopic         `json:"repositoryTopics"`
	PrimaryLanguage               *RepositoryLanguage       `json:"primaryLanguage"`
	Languages                     []RepositoryLanguageEdge  `json:"languages"`
	IssueTemplates                []RepositoryIssueTemplate `json:"issueTemplates"`
	PullRequestTemplates          []RepositoryPullTemplate  `json:"pullRequestTemplates"`
	Labels                        []Label                   `json:"labels"`
	Milestones                    []Milestone               `json:"milestones"`
	LatestRelease                 *RepositoryRelease        `json:"latestRelease"`
	AssignableUsers               []IssueUser               `json:"assignableUsers"`
	MentionableUsers              []IssueUser               `json:"mentionableUsers"`
	Projects                      []RepositoryProject       `json:"projects"`
	ProjectsV2                    RepositoryProjectsV2      `json:"projectsV2"`
}

// RepositoryUser is the owner of a repository.
type RepositoryUser struct {
	ID    string `json:"id"`
	Login string `json:"login"`
}

// RepositoryUserRef names another repository.
type RepositoryUserRef struct {
	ID    string         `json:"id"`
	Name  string         `json:"name"`
	Owner RepositoryUser `json:"owner"`
}

// BranchRef names a branch.
type BranchRef struct {
	Name string `json:"name"`
}

// RepositoryViewer is the optional capability behind gh repo view: every
// gh --json repository field, and the README.
// Owner: group G3.
type RepositoryViewer interface {
	// RepositoryView returns repo with the requested gh repo view --json
	// fields. A missing repository wraps fs.ErrNotExist.
	RepositoryView(ctx context.Context, repo string, fields []string) (*Repository, error)
	// Readme returns the README at ref, or on the default branch when ref is
	// empty. A repository without one wraps fs.ErrNotExist.
	Readme(ctx context.Context, repo, ref string) (*Readme, error)
}

// Readme is a repository README.
type Readme struct {
	// Filename is the README's file name, such as README.md.
	Filename string
	Content  string
	// URL is its web URL.
	URL string
}

// RepositoryCount is a total count, such as the number of watchers.
type RepositoryCount struct {
	TotalCount int `json:"totalCount"`
}

// RepositoryCodeOfConduct is a repository's code of conduct.
type RepositoryCodeOfConduct struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	URL  string `json:"url"`
}

// RepositoryContactLink is an issue template contact link.
type RepositoryContactLink struct {
	About string `json:"about"`
	Name  string `json:"name"`
	URL   string `json:"url"`
}

// RepositoryFundingLink is a funding link.
type RepositoryFundingLink struct {
	Platform string `json:"platform"`
	URL      string `json:"url"`
}

// RepositoryLicense is a repository's license.
type RepositoryLicense struct {
	Key      string `json:"key"`
	Name     string `json:"name"`
	Nickname string `json:"nickname"`
}

// RepositoryTopic is a topic.
type RepositoryTopic struct {
	Name string `json:"name"`
}

// RepositoryLanguage is a programming language.
type RepositoryLanguage struct {
	Name string `json:"name"`
}

// RepositoryLanguageEdge is a language and its size in bytes.
type RepositoryLanguageEdge struct {
	Size int                `json:"size"`
	Node RepositoryLanguage `json:"node"`
}

// RepositoryIssueTemplate is an issue template.
type RepositoryIssueTemplate struct {
	Name  string `json:"name"`
	Title string `json:"title"`
	Body  string `json:"body"`
	About string `json:"about"`
}

// RepositoryPullTemplate is a pull request template.
type RepositoryPullTemplate struct {
	Filename string `json:"filename"`
	Body     string `json:"body"`
}

// RepositoryRelease is a release.
type RepositoryRelease struct {
	Name        string    `json:"name"`
	TagName     string    `json:"tagName"`
	URL         string    `json:"url"`
	PublishedAt time.Time `json:"publishedAt"`
}

// RepositoryProject is a classic project.
type RepositoryProject struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Number       int    `json:"number"`
	ResourcePath string `json:"resourcePath"`
}

// RepositoryProjectsV2 lists Projects. gh exports it as {"Nodes": [...]},
// with a capitalized key, and so does this type.
type RepositoryProjectsV2 struct {
	Nodes []RepositoryProjectV2 `json:"Nodes"`
}

// RepositoryProjectV2 is a project.
type RepositoryProjectV2 struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	Number       int    `json:"number"`
	ResourcePath string `json:"resourcePath"`
	Closed       bool   `json:"closed"`
	URL          string `json:"url"`
}
