package scm

import "time"

// Repository is repository metadata in the shape of gh repo view --json.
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
