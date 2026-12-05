package scm

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Memory is an in-process repository provider for tests and embedded examples.
// Multiple sessions may share an instance. Its zero value is ready for use.
type Memory struct {
	mu    sync.RWMutex
	repos map[string]*memoryRepo
}

func NewMemory() *Memory { return &Memory{} }

// The in-memory provider records this identity as every commit's author.
const (
	MemoryAuthorName  = "AgentFS"
	MemoryAuthorEmail = "agentfs@localhost"
)

func (m *Memory) PublishAuthor(string) (string, string, bool) {
	return MemoryAuthorName, MemoryAuthorEmail, true
}

type memoryRepo struct {
	head     string
	branches map[string]string
	tags     map[string]string
	commits  map[string]*snapshot
}

type snapshot struct {
	commit Commit
	stamp  time.Time // the timestamp given to identify
	files  map[string]memoryFile
}

type memoryFile struct {
	Mode fs.FileMode
	Data []byte
}

// Seed creates a repository and its initial branch. Seeded files are regular
// files. Use SeedFiles for executables and symbolic links in the first commit.
func (m *Memory) Seed(repo, branch string, files map[string][]byte) (string, error) {
	changes := make([]Change, 0, len(files))
	for name, data := range files {
		changes = append(changes, Change{Path: name, Data: data})
	}
	return m.SeedFiles(repo, branch, changes)
}

// SeedFiles is like Seed but takes each file's mode from its change, as
// Publish does: zero means a regular 0644 file. Deletions are invalid. The
// commit ID depends only on the files, so seeding the same files into another
// Memory reproduces it.
func (m *Memory) SeedFiles(repo, branch string, files []Change) (string, error) {
	if repo == "" || branch == "" {
		return "", fmt.Errorf("empty repository or branch: %w", fs.ErrInvalid)
	}
	s := &snapshot{files: make(map[string]memoryFile, len(files))}
	for _, file := range files {
		mode := file.Mode
		if mode == 0 {
			mode = 0o644
		}
		if file.Delete || !mode.IsRegular() && mode.Type() != fs.ModeSymlink {
			return "", fmt.Errorf("seed %q: %w", file.Path, fs.ErrInvalid)
		}
		if _, dup := s.files[file.Path]; dup {
			return "", fmt.Errorf("duplicate file %q: %w", file.Path, fs.ErrInvalid)
		}
		s.files[file.Path] = memoryFile{Mode: mode, Data: bytes.Clone(file.Data)}
	}
	if err := validateTree(s.files); err != nil {
		return "", err
	}
	s.identify(nil, "Initial commit", time.Time{})

	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.repos[repo]; exists {
		return "", fmt.Errorf("repository %q: %w", repo, fs.ErrExist)
	}
	if m.repos == nil {
		m.repos = make(map[string]*memoryRepo)
	}
	m.repos[repo] = &memoryRepo{
		head:     branch,
		branches: map[string]string{branch: s.commit.ID},
		commits:  map[string]*snapshot{s.commit.ID: s},
	}
	return s.commit.ID, nil
}

func (s *snapshot) identify(parents []string, message string, timestamp time.Time) {
	s.stamp = timestamp
	h := sha256.New()
	// String-keyed maps have deterministic order in JSON.
	enc := json.NewEncoder(h)
	parent := ""
	if len(parents) > 0 {
		parent = parents[0]
	}
	_ = enc.Encode(parent)
	// Only merges encode further parents, so other commit IDs are unchanged.
	for _, other := range parents[min(1, len(parents)):] {
		_ = enc.Encode(other)
	}
	_ = enc.Encode(message)
	_ = enc.Encode(timestamp.Unix())
	_ = enc.Encode(s.files)
	// A commit without a supplied time is dated at the Unix epoch.
	if timestamp.IsZero() {
		timestamp = time.Unix(0, 0)
	}
	author := Signature{Name: MemoryAuthorName, Email: MemoryAuthorEmail, When: timestamp.UTC()}
	s.commit = Commit{ID: hex.EncodeToString(h.Sum(nil)), Message: message, Author: author}
	if parent != "" {
		s.commit.Parents = slices.Clone(parents)
	}
}

func validateName(name string) error {
	if name == "." || !fs.ValidPath(name) || strings.IndexByte(name, 0) >= 0 {
		return fmt.Errorf("repository path %q: %w", name, fs.ErrInvalid)
	}
	return nil
}

func validateTree(files map[string]memoryFile) error {
	for name := range files {
		if err := validateName(name); err != nil {
			return err
		}
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			if _, file := files[parent]; file {
				return fmt.Errorf("file %q used as a directory: %w", parent, fs.ErrInvalid)
			}
		}
	}
	return nil
}

func (m *Memory) CreateBranch(repo, branch, commit string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.repos[repo]
	if r == nil || r.commits[commit] == nil {
		return fs.ErrNotExist
	}
	if branch == "" {
		return fs.ErrInvalid
	}
	if _, exists := r.branches[branch]; exists {
		return fs.ErrExist
	}
	r.branches[branch] = commit
	return nil
}

// CreateTag adds a lightweight tag. Memory does not model annotated tag
// objects, so every tag points directly to its commit.
func (m *Memory) CreateTag(repo, name, commit string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.repos[repo]
	if r == nil || r.commits[commit] == nil {
		return fs.ErrNotExist
	}
	if !ValidTagName(name) {
		return fmt.Errorf("tag name %q: %w", name, fs.ErrInvalid)
	}
	if _, exists := r.tags[name]; exists {
		return fs.ErrExist
	}
	if r.tags == nil {
		r.tags = make(map[string]string)
	}
	r.tags[name] = commit
	return nil
}

// Tags lists the repository's tags sorted by name.
func (m *Memory) Tags(ctx context.Context, repo string) ([]Tag, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r := m.repos[repo]
	if r == nil {
		return nil, fs.ErrNotExist
	}
	tags := make([]Tag, 0, len(r.tags))
	for name, commit := range r.tags {
		tags = append(tags, Tag{Name: name, Commit: commit})
	}
	sort.Slice(tags, func(i, j int) bool { return tags[i].Name < tags[j].Name })
	return tags, nil
}

// Resolve tries HEAD, a qualified refs/heads/ or refs/tags/ name, a branch,
// a tag, a full commit ID, and then a unique prefix of at least four
// lowercase hex digits.
func (m *Memory) Resolve(ctx context.Context, repo, ref string) (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	r := m.repos[repo]
	if r == nil {
		return "", fs.ErrNotExist
	}
	if ref == "" || ref == "HEAD" {
		ref = r.head
	}
	if branch, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
		if commit, ok := r.branches[branch]; ok {
			return commit, nil
		}
		return "", fs.ErrNotExist
	}
	if tag, ok := strings.CutPrefix(ref, "refs/tags/"); ok {
		if commit, ok := r.tags[tag]; ok {
			return commit, nil
		}
		return "", fs.ErrNotExist
	}
	if strings.HasPrefix(ref, "refs/") {
		return "", fs.ErrNotExist
	}
	if commit, ok := r.branches[ref]; ok {
		return commit, nil
	}
	if commit, ok := r.tags[ref]; ok {
		return commit, nil
	}
	if r.commits[ref] != nil {
		return ref, nil
	}
	if len(ref) < 4 || strings.Trim(ref, "0123456789abcdef") != "" {
		return "", fs.ErrNotExist
	}
	match := ""
	for id := range r.commits {
		if strings.HasPrefix(id, ref) {
			if match != "" {
				return "", fmt.Errorf("ambiguous commit prefix %q: %w", ref, fs.ErrNotExist)
			}
			match = id
		}
	}
	if match == "" {
		return "", fs.ErrNotExist
	}
	return match, nil
}

func (m *Memory) immutable(ctx context.Context, repo, commit string) (*snapshot, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r := m.repos[repo]
	if r == nil || r.commits[commit] == nil {
		return nil, fs.ErrNotExist
	}
	return r.commits[commit], nil
}

func (m *Memory) ReadDir(ctx context.Context, repo, commit, dir string) ([]Entry, error) {
	if dir != "" {
		if err := validateName(dir); err != nil {
			return nil, err
		}
	}
	s, err := m.immutable(ctx, repo, commit)
	if err != nil {
		return nil, err
	}
	prefix := ""
	if dir != "" {
		if _, file := s.files[dir]; file {
			return nil, &fs.PathError{Op: "readdir", Path: dir, Err: fs.ErrNotExist}
		}
		prefix = dir + "/"
	}
	children := make(map[string]fs.FileMode)
	for name, file := range s.files {
		if rel, ok := strings.CutPrefix(name, prefix); ok {
			child, _, nested := strings.Cut(rel, "/")
			if nested {
				children[child] = fs.ModeDir | 0o755
			} else {
				children[child] = file.Mode
			}
		}
	}
	if len(children) == 0 && dir != "" {
		return nil, &fs.PathError{Op: "readdir", Path: dir, Err: fs.ErrNotExist}
	}
	out := make([]Entry, 0, len(children))
	for name, mode := range children {
		out = append(out, Entry{Name: name, Mode: mode})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *Memory) ReadFile(ctx context.Context, repo, commit, name string) ([]byte, error) {
	if err := validateName(name); err != nil {
		return nil, err
	}
	s, err := m.immutable(ctx, repo, commit)
	if err != nil {
		return nil, err
	}
	f, ok := s.files[name]
	if !ok {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrNotExist}
	}
	return bytes.Clone(f.Data), nil
}

func (m *Memory) Branches(ctx context.Context, repo string) ([]string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r := m.repos[repo]
	if r == nil {
		return nil, fs.ErrNotExist
	}
	names := make([]string, 0, len(r.branches))
	for name := range r.branches {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// Log follows first parents, so it omits commits that a merge brought in.
func (m *Memory) Log(ctx context.Context, repo, commit string, limit int) ([]Commit, error) {
	s, err := m.immutable(ctx, repo, commit)
	if err != nil {
		return nil, err
	}
	var commits []Commit
	for len(commits) < limit {
		c := s.commit
		c.Parents = append([]string(nil), c.Parents...)
		commits = append(commits, c)
		if len(c.Parents) == 0 {
			break
		}
		s, err = m.immutable(ctx, repo, c.Parents[0])
		if err != nil {
			return nil, err
		}
	}
	return commits, nil
}

func (m *Memory) Publish(ctx context.Context, repo, branch, parent string, changes []Change, message string) (string, error) {
	return m.publish(ctx, repo, branch, []string{parent}, changes, message)
}

// PublishMerge commits a merge of the branch tip parents[0] with the other
// parents. Changes apply to the first parent's tree, as git diff of the first
// parent and the merge would show them.
func (m *Memory) PublishMerge(ctx context.Context, repo, branch string, parents []string, changes []Change, message string) (string, error) {
	if len(parents) < 2 {
		return "", fmt.Errorf("merge needs at least two parents: %w", fs.ErrInvalid)
	}
	for _, other := range parents[1:] {
		if _, err := m.immutable(ctx, repo, other); err != nil {
			return "", err
		}
	}
	return m.publish(ctx, repo, branch, parents, changes, message)
}

func (m *Memory) publish(ctx context.Context, repo, branch string, parents []string, changes []Change, message string) (string, error) {
	parent := parents[0]
	base, err := m.immutable(ctx, repo, parent)
	if err != nil {
		return "", err
	}
	s := &snapshot{files: make(map[string]memoryFile, len(base.files))}
	maps.Copy(s.files, base.files)
	seen := make(map[string]bool)
	for _, change := range changes {
		if err := validateName(change.Path); err != nil {
			return "", err
		}
		if seen[change.Path] {
			return "", fmt.Errorf("duplicate change to %q: %w", change.Path, fs.ErrInvalid)
		}
		seen[change.Path] = true
		if change.Delete {
			delete(s.files, change.Path)
			continue
		}
		mode := change.Mode
		if mode == 0 {
			mode = 0o644
		}
		if !mode.IsRegular() && mode.Type() != fs.ModeSymlink {
			return "", fmt.Errorf("unsupported file mode %v: %w", mode, fs.ErrInvalid)
		}
		s.files[change.Path] = memoryFile{Mode: mode, Data: bytes.Clone(change.Data)}
	}
	if err := validateTree(s.files); err != nil {
		return "", err
	}
	timestamp, _ := CommitTime(ctx)
	s.identify(parents, message, timestamp)

	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	r := m.repos[repo]
	tip := r.branches[branch]
	if tip != parent {
		// A prior attempt may have advanced the branch through this commit
		// and later commits before its session checkpoint became durable.
		if r.commits[s.commit.ID] != nil {
			for tip != "" {
				if tip == s.commit.ID {
					return tip, nil
				}
				parents := r.commits[tip].commit.Parents
				if len(parents) == 0 || tip == parent {
					break
				}
				tip = parents[0]
			}
		}
		return "", ErrConflict
	}
	r.commits[s.commit.ID] = s
	r.branches[branch] = s.commit.ID
	return s.commit.ID, nil
}
