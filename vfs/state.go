// Package vfs implements the session's virtual filesystem.
package vfs

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// StateVersion identifies the JSON representation written for sessions.
const StateVersion = 4

// Node kinds used by the working tree, index and local commits.
const (
	File   = "file"
	Dir    = "dir"
	Delete = "delete"
)

// State contains the data needed to reconstruct a workspace on another worker.
// All path keys are canonical absolute virtual paths. Functions holds shell
// definitions as raw source bytes. Blobs contains only session-created content;
// remotely stored files are addressed by mount commit.
type State struct {
	Version   int                      `json:"version"`
	Cwd       string                   `json:"cwd"`
	Env       map[string]string        `json:"env,omitempty"`
	Functions map[string][]byte        `json:"functions,omitempty"`
	Mounts    map[string]Mount         `json:"mounts,omitempty"`
	Overlay   map[string]Node          `json:"overlay,omitempty"`
	Index     map[string]Node          `json:"index,omitempty"`
	Pending   map[string][]LocalCommit `json:"pending,omitempty"`
	Blobs     map[string][]byte        `json:"blobs,omitempty"`
	// Modified holds logical modification times by absolute working path.
	Modified          map[string]int64 `json:"modified,omitempty"`
	ModificationClock int64            `json:"modification_clock,omitempty"`
}

// MarshalJSON writes the current snapshot format. Older workers reject the
// new version rather than discarding virtual modification times on save.
func (s State) MarshalJSON() ([]byte, error) {
	if err := validateStateVersion(s.Version); err != nil {
		return nil, err
	}
	type snapshot State
	s.Version = StateVersion
	return json.Marshal(snapshot(s))
}

// Mount binds a path to a repository at an immutable remote commit.
// Branch is the optional remote ref used for publication. A mount without
// a branch has a detached HEAD. DetachedAt then optionally names the ref it
// was checked out from, such as "v1.0" or "refs/heads/main"; Git shows the
// abbreviated commit when it is empty.
type Mount struct {
	Provider   string `json:"provider"`
	Repository string `json:"repository"`
	Commit     string `json:"commit"`
	Branch     string `json:"branch,omitempty"`
	DetachedAt string `json:"detached_at,omitempty"`
}

// maxDetachedLabel bounds the ref name recorded for a detached HEAD.
const maxDetachedLabel = 1024

// ValidDetachedLabel reports whether label can be recorded as a mount's
// DetachedAt: valid UTF-8 of at most 1024 bytes without spaces or control
// characters.
func ValidDetachedLabel(label string) bool {
	if len(label) > maxDetachedLabel || !utf8.ValidString(label) {
		return false
	}
	for _, c := range label {
		if c == ' ' || unicode.IsControl(c) {
			return false
		}
	}
	return true
}

// Node represents a directory, file version or deletion. File nodes carry a
// reference to immutable data in State.Blobs.
type Node struct {
	Kind string      `json:"kind"`
	Ref  string      `json:"content_ref,omitempty"`
	Mode fs.FileMode `json:"mode,omitempty"`
}

// LocalCommit records an unpublished delta relative to the preceding local
// commit, or to the mount's remote commit for the first delta.
type LocalCommit struct {
	CreatedAt time.Time       `json:"created_at"`
	ID        string          `json:"id"`
	Message   string          `json:"message"`
	Changes   map[string]Node `json:"changes"`
}

func NewState() *State {
	s := &State{Version: StateVersion, Cwd: "/"}
	s.InitMaps()
	return s
}

// InitMaps initializes maps that may have been omitted in a JSON snapshot.
func (s *State) InitMaps() {
	if s.Env == nil {
		s.Env = make(map[string]string)
	}
	if s.Functions == nil {
		s.Functions = make(map[string][]byte)
	}
	if s.Mounts == nil {
		s.Mounts = make(map[string]Mount)
	}
	if s.Overlay == nil {
		s.Overlay = make(map[string]Node)
	}
	if s.Index == nil {
		s.Index = make(map[string]Node)
	}
	if s.Pending == nil {
		s.Pending = make(map[string][]LocalCommit)
	}
	if s.Blobs == nil {
		s.Blobs = make(map[string][]byte)
	}
}

// Clone returns a writable session with independent maps, function sources,
// commit chains and blob contents.
func (s *State) Clone() *State {
	if s == nil {
		return nil
	}
	c := *s
	c.Env = maps.Clone(s.Env)
	c.Functions = make(map[string][]byte, len(s.Functions))
	for name, source := range s.Functions {
		c.Functions[name] = bytes.Clone(source)
	}
	c.Mounts = maps.Clone(s.Mounts)
	c.Overlay = maps.Clone(s.Overlay)
	c.Modified = maps.Clone(s.Modified)
	c.Index = maps.Clone(s.Index)
	c.Pending = make(map[string][]LocalCommit, len(s.Pending))
	for root, chain := range s.Pending {
		commits := make([]LocalCommit, len(chain))
		for i, commit := range chain {
			commits[i] = commit
			commits[i].Changes = maps.Clone(commit.Changes)
		}
		c.Pending[root] = commits
	}
	c.Blobs = make(map[string][]byte, len(s.Blobs))
	for ref, data := range s.Blobs {
		c.Blobs[ref] = bytes.Clone(data)
	}
	c.InitMaps()
	return &c
}

func blobRef(data []byte) string {
	hash := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(hash[:])
}

func (s *State) storeBlob(data []byte) string {
	ref := blobRef(data)
	if _, ok := s.Blobs[ref]; !ok {
		s.Blobs[ref] = bytes.Clone(data)
	}
	return ref
}

// Prune discards blobs after their last working, staged and committed
// references are removed. Call it before persisting a snapshot.
func (s *State) Prune() {
	used := make(map[string]struct{})
	mark := func(nodes map[string]Node) {
		for _, node := range nodes {
			if node.Kind == File {
				used[node.Ref] = struct{}{}
			}
		}
	}
	mark(s.Overlay)
	mark(s.Index)
	for _, chain := range s.Pending {
		for _, commit := range chain {
			mark(commit.Changes)
		}
	}
	for ref := range s.Blobs {
		if _, ok := used[ref]; !ok {
			delete(s.Blobs, ref)
		}
	}
}

func validStatePath(p string) bool {
	return path.IsAbs(p) && path.Clean(p) == p && utf8.ValidString(p) && !strings.ContainsRune(p, '\x00')
}

func validFunctionName(name string) bool {
	for i, c := range name {
		switch {
		case c == '_', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', i > 0 && c >= '0' && c <= '9':
		default:
			return false
		}
	}
	return name != ""
}

func (s *State) containingMount(p string) (string, bool) {
	for {
		if _, ok := s.Mounts[p]; ok {
			return p, true
		}
		if p == "/" {
			return "", false
		}
		p = path.Dir(p)
	}
}

func (s *State) validateNode(p string, node Node) error {
	if p == "/" || !validStatePath(p) {
		return fmt.Errorf("invalid node path %q", p)
	}
	if inDeviceDir(p) {
		return fmt.Errorf("%q is inside the reserved %s directory", p, deviceDir)
	}
	switch node.Kind {
	case File:
		if !node.Mode.IsRegular() && node.Mode.Type() != fs.ModeSymlink {
			return fmt.Errorf("%q: unsupported file mode %v", p, node.Mode)
		}
		if _, ok := s.Blobs[node.Ref]; !ok {
			return fmt.Errorf("%q: missing blob %q", p, node.Ref)
		}
	case Dir:
		if node.Ref != "" || (node.Mode.Type() != 0 && node.Mode.Type() != fs.ModeDir) {
			return fmt.Errorf("%q: invalid directory", p)
		}
	case Delete:
		if node.Ref != "" || node.Mode != 0 {
			return fmt.Errorf("%q: invalid deletion", p)
		}
	default:
		return fmt.Errorf("%q: unknown node kind %q", p, node.Kind)
	}
	return nil
}

func validateStateVersion(version int) error {
	switch version {
	case 1, 2, 3, StateVersion:
		return nil
	default:
		return fmt.Errorf("unsupported session version %d", version)
	}
}

// Validate checks supported snapshot versions without contacting a
// provider. It verifies workspace boundaries and every stored blob digest.
func (s *State) Validate() error {
	if s == nil {
		return fmt.Errorf("missing session state")
	}
	if err := validateStateVersion(s.Version); err != nil {
		return err
	}
	if !validStatePath(s.Cwd) {
		return fmt.Errorf("invalid working directory %q", s.Cwd)
	}
	if s.ModificationClock < 0 {
		return fmt.Errorf("invalid modification clock %d", s.ModificationClock)
	}
	for p, stamp := range s.Modified {
		if !validStatePath(p) || inDeviceDir(p) || stamp <= 0 || stamp > s.ModificationClock {
			return fmt.Errorf("invalid virtual modification time at %q", p)
		}
	}
	// The shell checks the syntax and policy when loading a definition.
	for name, source := range s.Functions {
		if !validFunctionName(name) || len(source) == 0 || bytes.IndexByte(source, 0) >= 0 {
			return fmt.Errorf("invalid shell function %q", name)
		}
	}
	for ref, data := range s.Blobs {
		if ref != blobRef(data) {
			return fmt.Errorf("invalid session blob digest %q", ref)
		}
	}
	// The root of each mount and its ancestors must remain directories.
	mountPaths := make(map[string]bool)
	for root, mount := range s.Mounts {
		if !validStatePath(root) || mount.Provider == "" || mount.Repository == "" || mount.Commit == "" || inDeviceDir(root) {
			return fmt.Errorf("invalid mount %q", root)
		}
		if mount.DetachedAt != "" && (mount.Branch != "" || !ValidDetachedLabel(mount.DetachedAt)) {
			return fmt.Errorf("invalid detached HEAD label at mount %q", root)
		}
		if root != "/" {
			if outer, ok := s.containingMount(path.Dir(root)); ok {
				return fmt.Errorf("mount %q overlaps %q", root, outer)
			}
		}
		for p := root; !mountPaths[p]; p = path.Dir(p) {
			mountPaths[p] = true
		}
	}
	for p, node := range s.Overlay {
		if mountPaths[p] && node.Kind != Dir {
			return fmt.Errorf("%q would shadow a mount", p)
		}
		if err := s.validateNode(p, node); err != nil {
			return err
		}
	}
	for p, node := range s.Index {
		if err := s.validateNode(p, node); err != nil {
			return err
		}
		if root, ok := s.containingMount(p); !ok || p == root {
			return fmt.Errorf("staged path %q is outside a repository tree", p)
		}
	}
	for root, chain := range s.Pending {
		if _, ok := s.Mounts[root]; !ok {
			return fmt.Errorf("commit chain at unknown mount %q", root)
		}
		seen := make(map[string]bool)
		for _, commit := range chain {
			if commit.ID == "" || seen[commit.ID] {
				return fmt.Errorf("invalid local commit ID %q at %q", commit.ID, root)
			}
			seen[commit.ID] = true
			for p, node := range commit.Changes {
				if err := s.validateNode(p, node); err != nil {
					return err
				}
				if r, ok := s.containingMount(p); !ok || r != root || p == root {
					return fmt.Errorf("commit %q changes a path outside %q", commit.ID, root)
				}
			}
		}
	}
	return nil
}
