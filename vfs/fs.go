// The virtual filesystem uses only immutable provider reads and the session
// state. No virtual path is interpreted as a path on the execution host.
package vfs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/Suhaibinator/AgentFS/scm"
)

// FS is a single invocation's writable view. Supply providers authorized for
// this session. All durable changes go into State. Stage changes separately.
type FS struct {
	State     *State
	providers map[string]scm.Provider
	buffered  func(string) ([]byte, bool)
}

// WithBufferedWrites returns a view in which reads of existing regular
// files can see writes still buffered by the caller. The lookup receives
// an absolute virtual path. Base reads and persisted state are unaffected.
// This lets a shell expose an open output without storing a new immutable
// blob for each prefix written to it.
func (f *FS) WithBufferedWrites(lookup func(string) ([]byte, bool)) *FS {
	view := *f
	view.buffered = lookup
	return &view
}

func Open(state *State, providers map[string]scm.Provider) (*FS, error) {
	if err := state.Validate(); err != nil {
		return nil, err
	}
	for root, m := range state.Mounts {
		if providers[m.Provider] == nil {
			return nil, fmt.Errorf("mount %q: unavailable provider %q", root, m.Provider)
		}
	}
	state.InitMaps()
	return &FS{State: state, providers: providers}, nil
}

func (f *FS) Provider(name string) scm.Provider { return f.providers[name] }

func (f *FS) Abs(p string) string {
	if path.IsAbs(p) {
		return path.Clean(p)
	}
	return path.Join(f.State.Cwd, p)
}

func (f *FS) MountFor(p string) (string, Mount, bool) {
	root, ok := f.State.containingMount(f.Abs(p))
	return root, f.State.Mounts[root], ok
}

func (f *FS) absolutePath(ctx context.Context, p string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	a := f.Abs(p)
	if p == "" || !utf8.ValidString(p) || strings.ContainsRune(p, 0) || !validStatePath(a) {
		return "", &fs.PathError{Op: "resolve", Path: p, Err: fs.ErrInvalid}
	}
	return a, nil
}

func (f *FS) checkedPath(ctx context.Context, p string, working bool) (string, error) {
	a, err := f.absolutePath(ctx, p)
	if err != nil {
		return "", err
	}
	err = f.checkParentTraversal(p, func(dir string) error {
		return f.requireDirectory(ctx, dir, working)
	})
	return a, err
}

// checkParentTraversal checks directories that disappear when cleaning "..".
func (f *FS) checkParentTraversal(p string, check func(string) error) error {
	if !strings.Contains(p, "..") {
		return nil
	}
	current := f.State.Cwd
	if path.IsAbs(p) {
		current = "/"
	}
	for part := range strings.SplitSeq(p, "/") {
		if part == ".." {
			if err := check(current); err != nil {
				return err
			}
		}
		current = path.Join(current, part)
	}
	return nil
}

func directoryOperand(p string) bool {
	return strings.HasSuffix(p, "/") || path.Base(p) == "."
}

func pathErr(op, p string, err error) error { return &fs.PathError{Op: op, Path: p, Err: err} }

func dirPrefix(p string) string { return strings.TrimSuffix(p, "/") + "/" }

func directory(p string) scm.Entry {
	return scm.Entry{Name: path.Base(p), Mode: fs.ModeDir | 0755}
}

func nodeEntry(p string, n Node) scm.Entry {
	if n.Kind == Dir {
		return directory(p)
	}
	return scm.Entry{Name: path.Base(p), Mode: n.Mode}
}

// A mount and every parent needed to reach it are virtual directories.
func (f *FS) mountDir(p string) bool {
	if p == "/" {
		return true
	}
	for root := range f.State.Mounts {
		if root == p || strings.HasPrefix(root, dirPrefix(p)) {
			return true
		}
	}
	return false
}

type view struct {
	fs     *FS
	root   string
	mount  Mount
	layers []map[string]Node // oldest first
}

func (f *FS) view(p string, working bool) view {
	root, m, _ := f.MountFor(p)
	v := view{fs: f, root: root, mount: m}
	for _, commit := range f.State.Pending[root] {
		v.layers = append(v.layers, commit.Changes)
	}
	if working {
		v.layers = append(v.layers, f.State.Overlay)
	}
	return v
}

func ancestorKind(nodes map[string]Node, p string, kind string) bool {
	for p != "/" {
		p = path.Dir(p)
		if n, ok := nodes[p]; ok && n.Kind == kind {
			return true
		}
	}
	return false
}

func (v view) provider() scm.Provider { return v.fs.providers[v.mount.Provider] }

func (v view) relative(p string) string {
	return strings.TrimPrefix(strings.TrimPrefix(p, v.root), "/")
}

func (v view) remoteDir(ctx context.Context, relative string) ([]scm.Entry, error) {
	entries, err := v.provider().ReadDir(ctx, v.mount.Repository, v.mount.Commit, relative)
	if err != nil {
		return nil, readFailure(ctx, err)
	}
	for _, e := range entries {
		if err := scm.ValidateEntryName(e.Name); err != nil {
			return nil, readFailure(ctx, err)
		}
	}
	return entries, nil
}

func (v view) remoteStat(ctx context.Context, p string) (scm.Entry, error) {
	return v.remoteStatWithOID(ctx, p, nil)
}

// Walk tree entries so a provider can never follow a symlink when given a
// path such as "link/child". Permission and transport failures are preserved.
// Only request an object ID for the final component, when asked.
func (v view) remoteStatWithOID(ctx context.Context, p string, oid *string) (scm.Entry, error) {
	if v.root == "" {
		return scm.Entry{}, pathErr("stat", p, fs.ErrNotExist)
	}
	relative := v.relative(p)
	entry := directory(v.root)
	dir := ""
	for relative != "" {
		if !entry.Mode.IsDir() {
			return scm.Entry{}, pathErr("stat", p, fs.ErrNotExist)
		}
		var part string
		part, relative, _ = strings.Cut(relative, "/")
		var found bool
		var err error
		if oid != nil && relative == "" {
			var child scm.TreeEntry
			child, found, err = scm.LookupTreeEntry(ctx, v.provider(), v.mount.Repository, v.mount.Commit, dir, part)
			entry, *oid = child.Entry(), child.OID
		} else {
			entry, found, err = scm.LookupEntry(ctx, v.provider(), v.mount.Repository, v.mount.Commit, dir, part)
		}
		if err != nil {
			return scm.Entry{}, readFailure(ctx, err)
		}
		if !found {
			return scm.Entry{}, pathErr("stat", p, fs.ErrNotExist)
		}
		if relative != "" {
			dir = path.Join(dir, part)
		}
	}
	return entry, nil
}

// localNode resolves metadata supplied by the session, including implied
// directories. An empty node delegates this path to the mounted repository.
func (v view) localNode(p string) Node {
	if v.fs.mountDir(p) {
		return Node{Kind: Dir}
	}
	for _, nodes := range slices.Backward(v.layers) {
		if ancestorKind(nodes, p, File) {
			return Node{Kind: Delete}
		}
		n := nodes[p]
		if n.Kind == File || n.Kind == Dir {
			return n
		}
		// In Git, replacing file p with p/child deletes p and adds its
		// descendant in the same commit. That descendant implies a directory.
		prefix := dirPrefix(p)
		for child, childNode := range nodes {
			if childNode.Kind != Delete && strings.HasPrefix(child, prefix) {
				return Node{Kind: Dir}
			}
		}
		if n.Kind == Delete || ancestorKind(nodes, p, Delete) {
			return Node{Kind: Delete}
		}
	}
	return Node{}
}

func (v view) lookup(ctx context.Context, p string) (scm.Entry, string, error) {
	return v.lookupWithOID(ctx, p, nil)
}

func (v view) lookupWithOID(ctx context.Context, p string, oid *string) (scm.Entry, string, error) {
	n := v.localNode(p)
	switch n.Kind {
	case Delete:
		return scm.Entry{}, "", pathErr("stat", p, fs.ErrNotExist)
	case File, Dir:
		return nodeEntry(p, n), n.Ref, nil
	default:
		e, err := v.remoteStatWithOID(ctx, p, oid)
		return e, "", err
	}
}

func (f *FS) stat(ctx context.Context, p string, working bool, oid *string) (scm.Entry, error) {
	a, err := f.checkedPath(ctx, p, working)
	if err != nil {
		return scm.Entry{}, err
	}
	if e, ok := deviceEntry(a); ok {
		if directoryOperand(p) && !e.Mode.IsDir() {
			return scm.Entry{}, pathErr("stat", p, syscall.ENOTDIR)
		}
		return e, nil
	}
	e, _, err := f.view(a, working).lookupWithOID(ctx, a, oid)
	if err == nil && directoryOperand(p) && !e.Mode.IsDir() {
		return scm.Entry{}, pathErr("stat", p, syscall.ENOTDIR)
	}
	return e, err
}

func (f *FS) Stat(ctx context.Context, p string) (scm.Entry, error) {
	return f.stat(ctx, p, true, nil)
}

// BaseStat and BaseFile inspect HEAD, including unpublished commits.
func (f *FS) BaseStat(ctx context.Context, p string) (scm.Entry, error) {
	return f.stat(ctx, p, false, nil)
}

// BaseTreeStat is BaseStat with the provider's Git object ID for remote
// non-directory entries when known. Local and synthesized entries have no
// provider ID. Directory IDs are omitted because unpublished changes can
// modify a directory's contents without replacing the directory itself.
func (f *FS) BaseTreeStat(ctx context.Context, p string) (scm.TreeEntry, error) {
	var oid string
	e, err := f.stat(ctx, p, false, &oid)
	if err != nil {
		return scm.TreeEntry{}, err
	}
	if e.Mode.IsDir() {
		oid = ""
	}
	return scm.TreeEntry{Name: e.Name, Mode: e.Mode, OID: oid}, nil
}

func (f *FS) readFile(ctx context.Context, p string, working, allowLink bool) ([]byte, error) {
	a, err := f.checkedPath(ctx, p, working)
	if err != nil {
		return nil, err
	}
	if _, ok := deviceEntry(a); ok {
		if a == NullDevice && !directoryOperand(p) {
			return []byte{}, nil
		}
		return nil, pathErr("read", a, errors.New("not a regular file"))
	}
	v := f.view(a, working)
	e, ref, err := v.lookup(ctx, a)
	if err != nil {
		return nil, err
	}
	if directoryOperand(p) && !e.Mode.IsDir() {
		return nil, pathErr("read", p, syscall.ENOTDIR)
	}
	if e.Mode.IsDir() {
		return nil, pathErr("read", p, syscall.EISDIR)
	}
	if !e.Mode.IsRegular() && !(allowLink && e.Mode.Type() == fs.ModeSymlink) {
		return nil, pathErr("read", a, errors.New("not a regular file"))
	}
	if working && f.buffered != nil && e.Mode.IsRegular() {
		if data, ok := f.buffered(a); ok {
			return bytes.Clone(data), nil
		}
	}
	if ref != "" {
		return bytes.Clone(f.State.Blobs[ref]), nil
	}
	data, err := v.provider().ReadFile(ctx, v.mount.Repository, v.mount.Commit, v.relative(a))
	return data, readFailure(ctx, err)
}

func (f *FS) ReadFile(ctx context.Context, p string) ([]byte, error) {
	return f.readFile(ctx, p, true, false)
}

func (f *FS) BaseFile(ctx context.Context, p string) ([]byte, error) {
	return f.readFile(ctx, p, false, false)
}

// ReadBlob reads a working-tree Git blob, including the link text stored in
// a symbolic link. The link's target is never resolved.
func (f *FS) ReadBlob(ctx context.Context, p string) ([]byte, error) {
	return f.readFile(ctx, p, true, true)
}

// BaseBlob reads a HEAD blob, including the stored contents of a symbolic link.
func (f *FS) BaseBlob(ctx context.Context, p string) ([]byte, error) {
	return f.readFile(ctx, p, false, true)
}

// applyChildren merges one layer's implied directories and direct entries.
// A child may recreate a directory whose former file was deleted here.
func applyChildren(out map[string]scm.Entry, nodes map[string]Node, prefix string) {
	for key, n := range nodes {
		rel, ok := strings.CutPrefix(key, prefix)
		if !ok || rel == "" || strings.Contains(rel, "/") {
			continue
		}
		if n.Kind == Delete {
			delete(out, rel)
		} else {
			out[rel] = nodeEntry(rel, n)
		}
	}
	for key, n := range nodes {
		rel, ok := strings.CutPrefix(key, prefix)
		if !ok || n.Kind == Delete {
			continue
		}
		if first, _, nested := strings.Cut(rel, "/"); nested && nodes[prefix+first].Kind != File {
			out[first] = directory(first)
		}
	}
}

func (f *FS) readDir(ctx context.Context, p string, working bool) ([]scm.Entry, error) {
	a, err := f.checkedPath(ctx, p, working)
	if err != nil {
		return nil, err
	}
	switch a {
	case deviceDir:
		null, _ := deviceEntry(NullDevice)
		return []scm.Entry{null}, nil
	case NullDevice:
		return nil, pathErr("readdir", a, syscall.ENOTDIR)
	}
	v := f.view(a, working)
	local := v.localNode(a)
	switch local.Kind {
	case Delete:
		return nil, pathErr("readdir", a, fs.ErrNotExist)
	case File:
		return nil, pathErr("readdir", a, syscall.ENOTDIR)
	}

	start, useRemote := v.directoryLayers(a)
	out := make(map[string]scm.Entry)
	if useRemote {
		remote, statErr := v.remoteStat(ctx, a)
		switch {
		case statErr == nil && remote.Mode.IsDir():
			children, err := v.remoteDir(ctx, v.relative(a))
			if err != nil {
				return nil, err
			}
			for _, child := range children {
				out[child.Name] = child
			}
		case statErr != nil && (local.Kind == "" || !errors.Is(statErr, fs.ErrNotExist)):
			return nil, statErr
		case local.Kind == "":
			return nil, pathErr("readdir", a, syscall.ENOTDIR)
		}
	} else if local.Kind == "" {
		return nil, pathErr("readdir", a, fs.ErrNotExist)
	}
	prefix := dirPrefix(a)
	for _, nodes := range v.layers[start:] {
		applyChildren(out, nodes, prefix)
	}
	for root := range f.State.Mounts {
		if rest, match := strings.CutPrefix(root, prefix); match && rest != "" {
			first, _, _ := strings.Cut(rest, "/")
			out[first] = directory(first)
		}
	}
	entries := make([]scm.Entry, 0, len(out))
	for _, e := range out {
		entries = append(entries, e)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	return entries, nil
}

func (f *FS) ReadDir(ctx context.Context, p string) ([]scm.Entry, error) {
	return f.readDir(ctx, p, true)
}

func (f *FS) BaseDir(ctx context.Context, p string) ([]scm.Entry, error) {
	return f.readDir(ctx, p, false)
}

func (f *FS) requireDir(ctx context.Context, p string) error {
	return f.requireDirectory(ctx, p, true)
}

func (f *FS) requireDirectory(ctx context.Context, p string, working bool) error {
	e, err := f.stat(ctx, p, working, nil)
	if err != nil {
		return err
	}
	if !e.Mode.IsDir() {
		return pathErr("open directory", p, syscall.ENOTDIR)
	}
	return nil
}

func (f *FS) Chdir(ctx context.Context, p string) error {
	if err := f.requireDir(ctx, p); err != nil {
		return err
	}
	f.State.Cwd = f.Abs(p)
	return nil
}
