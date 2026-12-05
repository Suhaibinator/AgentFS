package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	agentfs "github.com/Suhaibinator/AgentFS"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/vfs"
)

const (
	// providerName names the in-memory provider that holds --mount imports.
	providerName = "local"
	// mountBranch is the branch each import is committed to.
	mountBranch = "main"
	// defaultMaxImportBytes caps the total size of the files of all mounts.
	defaultMaxImportBytes = 256 << 20
)

// mountSpec is one --mount PATH=DIR flag.
type mountSpec struct{ path, dir string }

// mountFlags collects repeated --mount flags.
type mountFlags []mountSpec

func (m *mountFlags) String() string {
	parts := make([]string, len(*m))
	for i, spec := range *m {
		parts[i] = spec.path + "=" + spec.dir
	}
	return strings.Join(parts, ",")
}

func (m *mountFlags) Set(value string) error {
	p, dir, ok := strings.Cut(value, "=")
	if !ok || p == "" || dir == "" {
		return errors.New("want PATH=DIR")
	}
	if !path.IsAbs(p) || path.Clean(p) != p || p == "/" {
		return fmt.Errorf("mount path %q must be a clean absolute path other than /", p)
	}
	for _, spec := range *m {
		if spec.path == p {
			return fmt.Errorf("%s is mounted twice", p)
		}
	}
	*m = append(*m, mountSpec{path: p, dir: dir})
	return nil
}

// workspace runs each script the way agentfs.Service does: it loads the state
// JSON, opens it, runs the script, then prunes, validates and saves it again.
type workspace struct {
	statePath string
	mounts    []mountSpec
	maxImport int64
	engine    *shell.Engine
	provider  *scm.Memory
	pins      map[string]string // mount path -> imported commit
	cwd       string            // working directory after the last load or run
}

func newWorkspace(statePath string, mounts []mountSpec) (*workspace, error) {
	w := &workspace{statePath: statePath, mounts: mounts, maxImport: defaultMaxImportBytes, engine: shell.New(), cwd: "/"}
	return w, w.importMounts()
}

// importMounts seeds a fresh provider with one commit per mount. The commit
// ID depends only on the imported files, so a later run that imports the same
// files can reopen a state file that pins it.
func (w *workspace) importMounts() error {
	w.provider = scm.NewMemory()
	w.pins = make(map[string]string, len(w.mounts))
	budget := w.maxImport
	for _, m := range w.mounts {
		files, size, err := readTree(m.dir, budget)
		if err != nil {
			return fmt.Errorf("mount %s: %w", m.path, err)
		}
		budget -= size
		id, err := w.provider.SeedFiles(m.path, mountBranch, files)
		if err != nil {
			return fmt.Errorf("mount %s: %w", m.path, err)
		}
		w.pins[m.path] = id
	}
	return nil
}

// readTree reads the regular files under dir, skipping .git, as repository
// changes. Executable files get mode 0755. Symbolic links and other special
// files are skipped. It fails once the files exceed limit bytes.
func readTree(dir string, limit int64) ([]scm.Change, int64, error) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, 0, err
	}
	if info, err := os.Stat(root); err != nil {
		return nil, 0, err
	} else if !info.IsDir() {
		return nil, 0, fmt.Errorf("%s is not a directory", dir)
	}
	var files []scm.Change
	var total int64
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == ".git" && p != root {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if total += info.Size(); total > limit {
			return fmt.Errorf("%s holds more than %d MiB of files; mount a smaller directory", dir, limit>>20)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		file := scm.Change{Path: filepath.ToSlash(rel), Data: data}
		if info.Mode()&0o111 != 0 {
			file.Mode = 0o755
		}
		files = append(files, file)
		return nil
	})
	return files, total, err
}

// freshState is the service's default workspace plus the imported mounts.
func freshState() *vfs.State {
	state := vfs.NewState()
	for _, p := range []string{"/scratch", "/tmp"} {
		state.Overlay[p] = vfs.Node{Kind: vfs.Dir}
	}
	return state
}

// load reads the state file, or starts a fresh workspace when there is none.
// It adds --mount repositories that the state lacks and checks that every
// mount's commit exists in this run's imports.
func (w *workspace) load(ctx context.Context) (*vfs.State, error) {
	state := freshState()
	data, err := os.ReadFile(w.statePath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		state = new(vfs.State)
		if err := json.Unmarshal(data, state); err != nil {
			return nil, fmt.Errorf("state file %s: %w; run :reset to start over", w.statePath, err)
		}
		state.InitMaps()
	}
	for _, m := range w.mounts {
		if _, ok := state.Mounts[m.path]; !ok {
			state.Mounts[m.path] = vfs.Mount{Provider: providerName, Repository: m.path, Commit: w.pins[m.path], Branch: mountBranch}
		}
	}
	for root, m := range state.Mounts {
		if _, ok := w.pins[root]; !ok || m.Provider != providerName {
			return nil, fmt.Errorf("the state file mounts %s, but no --mount %s=DIR was given; pass it, or run :reset (or delete %s) to start over", root, root, w.statePath)
		}
		if _, err := w.provider.Resolve(ctx, m.Repository, m.Commit); err != nil {
			return nil, fmt.Errorf("%s is at commit %.12s, which this run's import does not contain: "+
				"the directory changed, or the commit was pushed in an earlier run. Run :reset (or delete %s) to start over", root, m.Commit, w.statePath)
		}
	}
	w.cwd = state.Cwd
	return state, nil
}

// run executes one script. A nonzero status without an error is the
// script's own result. An error means the state could not be loaded, run or
// saved; it is never saved after an error, including cancellation.
func (w *workspace) run(ctx context.Context, script string, stdout, stderr io.Writer) (int, error) {
	state, err := w.load(ctx)
	if err != nil {
		return 1, err
	}
	fsys, err := vfs.Open(state, map[string]scm.Provider{providerName: w.provider})
	if err != nil {
		return 1, err
	}
	// As in the service, commits made by this script share one timestamp.
	status, err := w.engine.Run(scm.WithCommitTime(ctx, time.Now().UTC()), fsys, script, stdout, stderr)
	if ctx.Err() != nil {
		return 130, ctx.Err()
	}
	switch {
	case errors.Is(err, shell.ErrExecutionLimit):
		status = 1
		fmt.Fprintf(stderr, "exec: %v\n", err)
	case errors.Is(err, shell.ErrIntermediateLimit):
		status = 1
		fmt.Fprintln(stderr, "exec: pipeline, substitution, or redirected output exceeded its buffer limit. Narrow the command or page its direct output.")
	case err != nil:
		return 1, err
	}
	state.Prune()
	if err := state.Validate(); err != nil {
		return 1, err
	}
	data, err := state.MarshalJSON()
	if err != nil {
		return 1, err
	}
	if len(data) > agentfs.DefaultMaxStateBytes {
		fmt.Fprintf(stderr, "exec: workspace snapshot exceeds state byte limit (%d bytes). The previous workspace snapshot is still current.\n", agentfs.DefaultMaxStateBytes)
		return 1, nil
	}
	if err := writeFileAtomic(w.statePath, data); err != nil {
		return 1, err
	}
	w.cwd = state.Cwd
	return status, nil
}

// reset deletes the state file and imports the mounts again, as a new run of
// the program would.
func (w *workspace) reset() error {
	if err := os.Remove(w.statePath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	w.cwd = "/"
	return w.importMounts()
}

// writeFileAtomic replaces name with data through a temporary file and a
// rename, so an interrupted write never leaves a partial state file.
func writeFileAtomic(name string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(name), filepath.Base(name)+".*.tmp")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), name)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}
