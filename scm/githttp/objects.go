package githttp

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1" // Git's SHA-1 object format fixes the hash algorithm.
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
)

// TreeEntry describes an immediate child in an immutable Git tree.
// Gitlinks use fs.ModeIrregular, and symlinks use fs.ModeSymlink.
type TreeEntry struct {
	Name string
	Mode fs.FileMode
	OID  string
}

type changeNode struct {
	change   *scm.Change
	children map[string]*changeNode
}

type objectKind byte

const (
	commitObject objectKind = 1
	treeObject   objectKind = 2
	blobObject   objectKind = 3
)

type packObject struct {
	kind objectKind
	data []byte
}

type objectSet struct {
	objects []packObject
	seen    map[string]bool
}

func buildPack(ctx context.Context, parent string, changes []scm.Change, authorName, authorEmail, message string, timestamp time.Time, readTree func(context.Context, string) ([]TreeEntry, error)) (commitID string, pack []byte, err error) {
	if !validOID(parent) {
		return "", nil, fmt.Errorf("invalid parent object ID: %w", fs.ErrInvalid)
	}
	if strings.TrimSpace(authorName) == "" || strings.TrimSpace(authorEmail) == "" ||
		strings.ContainsAny(authorName+authorEmail, "\x00\r\n<>") || strings.ContainsRune(message, 0) {
		return "", nil, fmt.Errorf("invalid commit metadata: %w", fs.ErrInvalid)
	}

	root := &changeNode{}
	for i := range changes {
		change := &changes[i]
		if change.Path == "." || !fs.ValidPath(change.Path) || strings.ContainsRune(change.Path, 0) {
			return "", nil, fmt.Errorf("invalid change path %q: %w", change.Path, fs.ErrInvalid)
		}
		node := root
		for _, component := range strings.Split(change.Path, "/") {
			if strings.EqualFold(component, ".git") {
				return "", nil, fmt.Errorf("invalid Git path %q: %w", change.Path, fs.ErrInvalid)
			}
			if node.children == nil {
				node.children = make(map[string]*changeNode)
			}
			if node.children[component] == nil {
				node.children[component] = &changeNode{}
			}
			node = node.children[component]
		}
		if node.change != nil {
			return "", nil, fmt.Errorf("duplicate change to %q: %w", change.Path, fs.ErrInvalid)
		}
		node.change = change
	}

	builder := treeBuilder{read: readTree, objects: objectSet{seen: make(map[string]bool)}}
	tree, _, err := builder.buildTree(ctx, "", TreeEntry{Mode: fs.ModeDir}, root)
	if err != nil {
		return "", nil, err
	}
	identity := fmt.Sprintf("%s <%s> %d %s", authorName, authorEmail, timestamp.Unix(), timestamp.Format("-0700"))
	if !strings.HasSuffix(message, "\n") {
		message += "\n"
	}
	commit := fmt.Appendf(nil, "tree %s\nparent %s\nauthor %s\ncommitter %s\n\n%s", tree, strings.ToLower(parent), identity, identity, message)
	commitID = builder.objects.add(commitObject, "commit", commit)
	pack, err = builder.objects.pack(ctx)
	return commitID, pack, err
}

type treeBuilder struct {
	read    func(context.Context, string) ([]TreeEntry, error)
	objects objectSet
}

// buildTree returns a new tree ID and whether the resulting directory exists.
func (b *treeBuilder) buildTree(ctx context.Context, dir string, base TreeEntry, node *changeNode) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	entries := make(map[string]TreeEntry)
	if base.Mode.IsDir() {
		children, err := b.read(ctx, dir)
		if err != nil {
			return "", false, fmt.Errorf("read parent tree %q: %w", dir, err)
		}
		for _, entry := range children {
			if entry.Name == "" || entry.Name == "." || entry.Name == ".." ||
				strings.ContainsAny(entry.Name, "/\x00") || !validOID(entry.OID) {
				return "", false, fmt.Errorf("invalid entry %q in parent tree %q: %w", entry.Name, dir, fs.ErrInvalid)
			}
			if _, exists := entries[entry.Name]; exists {
				return "", false, fmt.Errorf("duplicate entry %q in parent tree %q: %w", entry.Name, dir, fs.ErrInvalid)
			}
			entries[entry.Name] = entry
		}
	}

	names := make([]string, 0, len(node.children))
	for name := range node.children {
		names = append(names, name)
	}
	sort.Strings(names)

	changed := false
	for _, name := range names {
		child := node.children[name]
		old := entries[name]
		childPath := name
		if dir != "" {
			childPath = dir + "/" + name
		}
		entry, err := b.applyChange(ctx, childPath, name, old, child)
		if err != nil {
			return "", false, err
		}
		if entry != old {
			changed = true
			if entry.OID == "" {
				delete(entries, name)
			} else {
				entries[name] = entry
			}
		}
	}

	if dir != "" {
		if base.Mode.IsDir() && !changed {
			return base.OID, true, nil
		}
		if len(entries) == 0 {
			return "", false, nil
		}
	}
	data, err := encodeTree(entries)
	if err != nil {
		return "", false, fmt.Errorf("encode tree %q: %w", dir, err)
	}
	return b.objects.add(treeObject, "tree", data), true, nil
}

func (b *treeBuilder) applyChange(ctx context.Context, path, name string, old TreeEntry, node *changeNode) (TreeEntry, error) {
	entry := old
	if node.change != nil && node.change.Delete && !old.Mode.IsDir() {
		entry = TreeEntry{}
	}
	if len(node.children) != 0 {
		id, exists, err := b.buildTree(ctx, path, old, node)
		if err != nil {
			return TreeEntry{}, err
		}
		if exists {
			if entry.OID != "" && !entry.Mode.IsDir() {
				return TreeEntry{}, fmt.Errorf("file %q used as a directory: %w", path, fs.ErrInvalid)
			}
			if !strings.EqualFold(entry.OID, id) {
				entry = TreeEntry{Name: name, Mode: fs.ModeDir, OID: id}
			}
		} else if old.Mode.IsDir() {
			entry = TreeEntry{}
		}
	}
	if node.change == nil || node.change.Delete {
		return entry, nil
	}
	if entry.Mode.IsDir() {
		return TreeEntry{}, fmt.Errorf("directory %q used as a file: %w", path, fs.ErrInvalid)
	}
	mode := node.change.Mode
	if !mode.IsRegular() && mode.Type() != fs.ModeSymlink {
		return TreeEntry{}, fmt.Errorf("unsupported mode %v for %q: %w", mode, path, fs.ErrInvalid)
	}
	id := hashObject("blob", node.change.Data)
	if !strings.EqualFold(old.OID, id) {
		b.objects.addHashed(id, blobObject, node.change.Data)
	}
	if old.OID != "" && strings.EqualFold(old.OID, id) && gitMode(old.Mode) == gitMode(mode) {
		return old, nil
	}
	return TreeEntry{Name: name, Mode: mode, OID: id}, nil
}

func gitMode(mode fs.FileMode) string {
	switch mode.Type() {
	case fs.ModeDir:
		return "40000"
	case fs.ModeSymlink:
		return "120000"
	case fs.ModeIrregular:
		return "160000"
	case 0:
		if mode.Perm()&0o111 != 0 {
			return "100755"
		}
		return "100644"
	default:
		return ""
	}
}

func encodeTree(entries map[string]TreeEntry) ([]byte, error) {
	sorted := make([]TreeEntry, 0, len(entries))
	for _, entry := range entries {
		sorted = append(sorted, entry)
	}
	sort.Slice(sorted, func(i, j int) bool {
		return treeSortName(sorted[i]) < treeSortName(sorted[j])
	})
	var data []byte
	for _, entry := range sorted {
		mode := gitMode(entry.Mode)
		if mode == "" {
			return nil, fmt.Errorf("unsupported mode %v for %q: %w", entry.Mode, entry.Name, fs.ErrInvalid)
		}
		data = append(data, mode...)
		data = append(data, ' ')
		data = append(data, entry.Name...)
		data = append(data, 0)
		data, _ = hex.AppendDecode(data, []byte(entry.OID)) // Entries carry validated or generated IDs.
	}
	return data, nil
}

func treeSortName(entry TreeEntry) string {
	if entry.Mode.IsDir() {
		return entry.Name + "/"
	}
	return entry.Name
}

func validOID(id string) bool {
	if len(id) != sha1.Size*2 {
		return false
	}
	var raw [sha1.Size]byte
	_, err := hex.Decode(raw[:], []byte(id))
	return err == nil && raw != [sha1.Size]byte{}
}

func hashObject(kind string, data []byte) string {
	hash := sha1.New()
	fmt.Fprintf(hash, "%s %d\x00", kind, len(data))
	hash.Write(data)
	return hex.EncodeToString(hash.Sum(nil))
}

func (s *objectSet) add(kind objectKind, name string, data []byte) string {
	id := hashObject(name, data)
	s.addHashed(id, kind, data)
	return id
}

func (s *objectSet) addHashed(id string, kind objectKind, data []byte) {
	if !s.seen[id] {
		s.seen[id] = true
		s.objects = append(s.objects, packObject{kind: kind, data: data})
	}
}

func (s *objectSet) pack(ctx context.Context) ([]byte, error) {
	var pack bytes.Buffer
	pack.WriteString("PACK")
	binary.Write(&pack, binary.BigEndian, uint32(2))
	binary.Write(&pack, binary.BigEndian, uint32(len(s.objects)))

	compressor := zlib.NewWriter(&pack)
	for _, object := range s.objects {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		writePackHeader(&pack, object.kind, len(object.data))
		compressor.Reset(&pack)
		if _, err := compressor.Write(object.data); err != nil {
			return nil, err
		}
		if err := compressor.Close(); err != nil {
			return nil, err
		}
	}
	digest := sha1.Sum(pack.Bytes())
	pack.Write(digest[:])
	return pack.Bytes(), nil
}

func writePackHeader(pack *bytes.Buffer, kind objectKind, size int) {
	part := byte(kind)<<4 | byte(size&0x0f)
	size >>= 4
	for size != 0 {
		pack.WriteByte(part | 0x80)
		part = byte(size & 0x7f)
		size >>= 7
	}
	pack.WriteByte(part)
}
