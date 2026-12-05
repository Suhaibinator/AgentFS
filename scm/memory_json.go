package scm

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"time"
)

// memoryJSON is the saved form of a Memory. File contents are stored once in
// Blobs, keyed by their SHA-256 digest.
type memoryJSON struct {
	Repositories map[string]memoryRepoJSON `json:"repositories"`
	Blobs        map[string][]byte         `json:"blobs"`
}

type memoryRepoJSON struct {
	Head     string                      `json:"head"`
	Branches map[string]string           `json:"branches"`
	Tags     map[string]string           `json:"tags,omitempty"`
	Commits  map[string]memoryCommitJSON `json:"commits"`
}

// memoryCommitJSON stores a commit's first parent in Parent and a merge's
// other parents, in order, in MergeParents.
type memoryCommitJSON struct {
	Parent       string                    `json:"parent,omitempty"`
	MergeParents []string                  `json:"merge_parents,omitempty"`
	Message      string                    `json:"message"`
	Time         time.Time                 `json:"time"`
	Files        map[string]memoryFileJSON `json:"files"`
}

type memoryFileJSON struct {
	Mode fs.FileMode `json:"mode"`
	Blob string      `json:"blob"`
}

// MarshalJSON saves every repository, branch, tag and commit, so that
// UnmarshalJSON can restore the provider in another process.
func (m *Memory) MarshalJSON() ([]byte, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := memoryJSON{Repositories: make(map[string]memoryRepoJSON, len(m.repos)), Blobs: make(map[string][]byte)}
	for name, r := range m.repos {
		repo := memoryRepoJSON{Head: r.head, Branches: r.branches, Tags: r.tags, Commits: make(map[string]memoryCommitJSON, len(r.commits))}
		for id, s := range r.commits {
			commit := memoryCommitJSON{Message: s.commit.Message, Time: s.stamp, Files: make(map[string]memoryFileJSON, len(s.files))}
			if len(s.commit.Parents) > 0 {
				commit.Parent = s.commit.Parents[0]
				commit.MergeParents = s.commit.Parents[1:]
			}
			for p, f := range s.files {
				sum := sha256.Sum256(f.Data)
				digest := hex.EncodeToString(sum[:])
				out.Blobs[digest] = f.Data
				commit.Files[p] = memoryFileJSON{Mode: f.Mode, Blob: digest}
			}
			repo.Commits[id] = commit
		}
		out.Repositories[name] = repo
	}
	return json.Marshal(out)
}

// UnmarshalJSON replaces the provider's repositories with those saved by
// MarshalJSON. It recomputes every commit ID and checks every reference.
func (m *Memory) UnmarshalJSON(data []byte) error {
	var in memoryJSON
	if err := json.Unmarshal(data, &in); err != nil {
		return err
	}
	if in.Repositories == nil {
		return fmt.Errorf("saved repositories: missing repositories: %w", fs.ErrInvalid)
	}
	for digest, blob := range in.Blobs {
		if sum := sha256.Sum256(blob); hex.EncodeToString(sum[:]) != digest {
			return fmt.Errorf("saved repositories: blob %q does not match its digest: %w", digest, fs.ErrInvalid)
		}
	}
	repos := make(map[string]*memoryRepo, len(in.Repositories))
	for name, saved := range in.Repositories {
		bad := func(format string, args ...any) error {
			return fmt.Errorf("saved repository %q: %s: %w", name, fmt.Sprintf(format, args...), fs.ErrInvalid)
		}
		r := &memoryRepo{head: saved.Head, branches: make(map[string]string), commits: make(map[string]*snapshot, len(saved.Commits))}
		for id, c := range saved.Commits {
			s := &snapshot{files: make(map[string]memoryFile, len(c.Files))}
			for p, f := range c.Files {
				blob, ok := in.Blobs[f.Blob]
				if !ok {
					return bad("missing blob %q", f.Blob)
				}
				if !f.Mode.IsRegular() && f.Mode.Type() != fs.ModeSymlink {
					return bad("unsupported mode %v at %q", f.Mode, p)
				}
				s.files[p] = memoryFile{Mode: f.Mode, Data: blob}
			}
			if err := validateTree(s.files); err != nil {
				return err
			}
			var parents []string
			if c.Parent != "" {
				parents = append([]string{c.Parent}, c.MergeParents...)
			} else if len(c.MergeParents) > 0 {
				return bad("commit %q has merge parents but no first parent", id)
			}
			s.identify(parents, c.Message, c.Time)
			if s.commit.ID != id {
				return bad("commit %q does not match its contents", id)
			}
			r.commits[id] = s
		}
		for id, s := range r.commits {
			for _, parent := range s.commit.Parents {
				if r.commits[parent] == nil {
					return bad("commit %q has a missing parent", id)
				}
			}
		}
		for branch, id := range saved.Branches {
			if branch == "" || r.commits[id] == nil {
				return bad("branch %q points to a missing commit", branch)
			}
			r.branches[branch] = id
		}
		if _, ok := r.branches[r.head]; !ok {
			return bad("missing head branch %q", r.head)
		}
		for tag, id := range saved.Tags {
			if !ValidTagName(tag) || r.commits[id] == nil {
				return bad("invalid tag %q", tag)
			}
			if r.tags == nil {
				r.tags = make(map[string]string)
			}
			r.tags[tag] = id
		}
		repos[name] = r
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.repos = repos
	return nil
}
