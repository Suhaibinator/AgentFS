package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	agentfs "github.com/Suhaibinator/AgentFS"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/shell/gh"
	"github.com/Suhaibinator/AgentFS/vfs"
)

const (
	// providerName names the in-memory provider that holds the repositories.
	providerName = "local"
	// mountBranch is the branch each import is committed to.
	mountBranch = "main"
	// defaultMaxImportBytes caps the total size of the files imported at once.
	// The repositories stay in memory, so a session uses several times this.
	defaultMaxImportBytes = 64 << 20
	// remoteSuffix names the file beside the state file that holds the
	// session's repositories.
	remoteSuffix = ".remote.json"
)

// mountSpec is one --mount PATH=DIR or --github PATH=OWNER/REPO[@REF] flag.
// source is the absolute host directory, or github:OWNER/REPO[@REF].
type mountSpec struct{ path, source string }

// mountFlag collects repeated --mount flags, or --github flags when github
// is set, into one list.
type mountFlag struct {
	specs  *[]mountSpec
	github bool
}

func (f mountFlag) String() string {
	if f.specs == nil {
		return ""
	}
	var parts []string
	for _, spec := range *f.specs {
		if repo, ok := strings.CutPrefix(spec.source, gitHubPrefix); ok && f.github {
			parts = append(parts, spec.path+"="+repo)
		} else if !ok && !f.github {
			parts = append(parts, spec.path+"="+spec.source)
		}
	}
	return strings.Join(parts, ",")
}

func (f mountFlag) Set(value string) error {
	want := "want PATH=DIR"
	if f.github {
		want = "want PATH=OWNER/REPO[@REF]"
	}
	p, arg, ok := strings.Cut(value, "=")
	if !ok || p == "" || arg == "" {
		return errors.New(want)
	}
	if !path.IsAbs(p) || path.Clean(p) != p || p == "/" {
		return fmt.Errorf("mount path %q must be a clean absolute path other than /", p)
	}
	for _, spec := range *f.specs {
		if spec.path == p {
			return fmt.Errorf("%s is mounted twice", p)
		}
	}
	source := gitHubPrefix + arg
	var err error
	if f.github {
		if _, _, err := parseGitHubRepo(arg); err != nil {
			return err
		}
	} else if source, err = filepath.Abs(arg); err != nil {
		return err
	}
	*f.specs = append(*f.specs, mountSpec{path: p, source: source})
	return nil
}

// remote is the session's in-memory Git provider. changed records an import
// or push that is not saved yet.
type remote struct {
	*scm.Memory
	changed bool
}

func (r *remote) Publish(ctx context.Context, repo, branch, parent string, changes []scm.Change, message string) (string, error) {
	id, err := r.Memory.Publish(ctx, repo, branch, parent, changes, message)
	if err == nil {
		r.changed = true
	}
	return id, err
}

// remoteFile is the saved form of the session's repositories.
type remoteFile struct {
	// Sources maps each mount path to the host directory it was imported
	// from, or to github:OWNER/REPO[@REF] for a GitHub repository, for the
	// banner and :reset.
	Sources      map[string]string `json:"sources"`
	Repositories *scm.Memory       `json:"repositories"`
}

// workspace runs each script the way agentfs.Service does: it decodes the
// state file with vfs.DecodeState, opens it, runs the script, then prunes it
// and saves it again with vfs.EncodeState. The repositories are saved in a second file when an import or push changes
// them, so the session no longer depends on the host directories.
type workspace struct {
	statePath   string
	stateDir    string            // the state file's directory, symlinks resolved
	sources     map[string]string // mount path -> host directory or GitHub source
	flags       []mountSpec       // this run's --mount and --github flags, for :reset
	maxImport   int64
	allowWrites bool // allow git push and gh writes to GitHub
	engine      *shell.Engine
	remote      *remote
	github      *gitHubRemote // nil until a GitHub mount needs it
	notes       io.Writer     // where warnings go
	loaded      fileStamp     // the remote file as last read or written
	mounts      map[string]vfs.Mount
	cwd         string // working directory for the prompt
	startOver   string // how to start over, for error messages
}

func (w *workspace) remotePath() string { return w.statePath + remoteSuffix }

// providers returns the providers for state's mounts, with r as the
// in-memory provider, connecting to GitHub if state mounts a repository
// from there.
func (w *workspace) providers(ctx context.Context, r *remote, state *vfs.State) (map[string]scm.Provider, error) {
	providers := map[string]scm.Provider{providerName: r}
	if w.github == nil && len(gitHubRepos(state)) == 0 {
		return providers, nil
	}
	g, err := w.gitHub(ctx)
	if err != nil {
		return nil, err
	}
	providers[gitHubProviderName] = g
	return providers, nil
}

// emptyStdinNote explains, in interactive mode, why a command that reads
// standard input, such as grep without a file, finds nothing: the shell's
// standard input is empty, where bash would wait for typed input.
func emptyStdinNote(command string, stderr io.Writer) io.Reader {
	fmt.Fprintf(stderr, "%s: reading standard input, which is empty in agentfs-shell; pass a file or use a pipe\n", command)
	return nil
}

// openWorkspace checks that the state file can be written, then opens the
// session it holds. Without a state file, it starts a fresh workspace on the
// repositories of an existing remote file. --mount and --github flags mount
// directories and repositories at paths that are not mounted yet; a flag for
// a path the session mounts from another source is ignored with a warning.
func openWorkspace(ctx context.Context, statePath string, mounts []mountSpec, maxImport int64, allowWrites bool, notes io.Writer) (*workspace, error) {
	engine := shell.New()
	gh.Register(engine, gh.Config{ReadOnly: !allowWrites})
	w := &workspace{statePath: statePath, flags: mounts, maxImport: maxImport, allowWrites: allowWrites, engine: engine,
		notes: notes, cwd: "/", startOver: "Run :reset to start over"}
	if err := checkWritable(statePath); err != nil {
		return nil, err
	}
	dir, err := filepath.Abs(filepath.Dir(statePath))
	if err == nil {
		w.stateDir, err = filepath.EvalSymlinks(dir)
	}
	if err != nil {
		return nil, err
	}
	state, err := readState(statePath)
	if err != nil {
		return nil, err
	}
	if err := w.reloadRemote(); err != nil {
		return nil, err
	}
	created := state == nil
	if created {
		// Keep the repositories, including pushes, and mount each branch
		// tip. A GitHub repository is mounted again from its source.
		state = freshState()
		for _, p := range slices.Sorted(maps.Keys(w.sources)) {
			if source := w.sources[p]; strings.HasPrefix(source, gitHubPrefix) {
				if err := w.mountGitHub(ctx, state, p, source); err != nil {
					return nil, err
				}
				continue
			}
			tip, err := w.remote.Resolve(ctx, p, mountBranch)
			if err != nil {
				return nil, fmt.Errorf("%s has no branch %s for %s: %w", w.remotePath(), mountBranch, p, err)
			}
			state.Mounts[p] = vfs.Mount{Provider: providerName, Repository: p, Commit: tip, Branch: mountBranch}
		}
	} else if len(state.Mounts) > 0 && w.loaded == (fileStamp{}) {
		return nil, fmt.Errorf("%s is missing. It holds the repositories that %s mounts. Remove %s to start over", w.remotePath(), statePath, statePath)
	}
	budget := w.maxImport
	for _, m := range mounts {
		if _, ok := state.Mounts[m.path]; ok {
			if source := w.sources[m.path]; source != m.source {
				flag, todo := "mount", "import the new directory"
				if repo, ok := strings.CutPrefix(m.source, gitHubPrefix); ok {
					flag, todo = "github", "mount the new repository"
					m.source = repo
				}
				fmt.Fprintf(notes, "agentfs-shell: ignoring --%s %s=%s: the session mounts %s from %s. Run :reset to %s\n",
					flag, m.path, m.source, m.path, describeSource(source), todo)
			}
			continue
		}
		if err := w.mount(ctx, w.remote, state, m.path, m.source, &budget); err != nil {
			return nil, err
		}
		w.sources[m.path] = m.source
	}
	if err := w.checkMounts(state, "Remove "+statePath+" to start a fresh workspace on the saved repositories"); err != nil {
		return nil, err
	}
	providers, err := w.providers(ctx, w.remote, state)
	if err != nil {
		return nil, err
	}
	if _, err := vfs.Open(state, providers); err != nil {
		return nil, fmt.Errorf("%s: %w", statePath, err)
	}
	if repos := gitHubRepos(state); allowWrites && len(repos) > 0 {
		fmt.Fprintf(notes, "agentfs-shell: --allow-writes: git push and gh commands can change %s on GitHub\n", strings.Join(repos, ", "))
	}
	w.cwd, w.mounts = state.Cwd, state.Mounts
	if created || w.remote.changed {
		return w, w.save(state)
	}
	return w, nil
}

// fileStamp identifies a version of a file by its size and modification time.
type fileStamp struct{ size, modified int64 }

func stamp(name string) fileStamp {
	info, err := os.Stat(name)
	if err != nil {
		return fileStamp{}
	}
	return fileStamp{info.Size(), info.ModTime().UnixNano()}
}

// reloadRemote reads the remote file again if it changed since this program
// last read or wrote it, as when another session pushed.
func (w *workspace) reloadRemote() error {
	current := stamp(w.remotePath())
	if w.remote != nil && current == w.loaded {
		return nil
	}
	saved, err := readRemote(w.remotePath())
	if err != nil {
		return err
	}
	if saved == nil {
		saved = &remoteFile{Repositories: scm.NewMemory()}
	}
	if saved.Sources == nil {
		saved.Sources = make(map[string]string)
	}
	w.remote, w.sources, w.loaded = &remote{Memory: saved.Repositories}, saved.Sources, current
	return nil
}

// checkMounts fails unless the remote file holds every commit mounted from
// it. GitHub mounts read their commits from GitHub.
func (w *workspace) checkMounts(state *vfs.State, startOver string) error {
	for _, root := range slices.Sorted(maps.Keys(state.Mounts)) {
		m := state.Mounts[root]
		if m.Provider == gitHubProviderName {
			continue
		}
		if m.Provider == providerName {
			if _, err := w.remote.Resolve(context.Background(), m.Repository, m.Commit); err == nil {
				continue
			}
		}
		return fmt.Errorf("%s doesn't contain commit %.12s for %s; another session may have changed it. %s", w.remotePath(), m.Commit, root, startOver)
	}
	return nil
}

// reset starts a fresh workspace from this run's --mount and --github
// flags, or without flags, from the sources the session came from. It names
// each source before mounting it.
func (w *workspace) reset(ctx context.Context, notes io.Writer) error {
	sources := make(map[string]string)
	for _, m := range w.flags {
		sources[m.path] = m.source
	}
	if len(sources) == 0 {
		if err := w.reloadRemote(); err != nil {
			return err
		}
		maps.Copy(sources, w.sources)
	}
	for _, p := range slices.Sorted(maps.Keys(sources)) {
		verb := "importing"
		if strings.HasPrefix(sources[p], gitHubPrefix) {
			verb = "mounting"
		}
		fmt.Fprintf(notes, "%s %s from %s\n", verb, p, describeSource(sources[p]))
	}
	return w.create(ctx, sources)
}

// create mounts sources in a fresh session and saves it. It changes nothing
// unless the mounts and the new workspace succeed, and it never replaces a
// file that is not a state or remote file.
func (w *workspace) create(ctx context.Context, sources map[string]string) error {
	if _, err := readState(w.statePath); err != nil {
		return err
	}
	if _, err := readRemote(w.remotePath()); err != nil {
		return err
	}
	fresh := &remote{Memory: scm.NewMemory(), changed: true}
	state := freshState()
	budget := w.maxImport
	for _, p := range slices.Sorted(maps.Keys(sources)) {
		if err := w.mount(ctx, fresh, state, p, sources[p], &budget); err != nil {
			return err
		}
	}
	providers, err := w.providers(ctx, fresh, state)
	if err != nil {
		return err
	}
	if _, err := vfs.Open(state, providers); err != nil {
		return err
	}
	previousRemote, previousSources := w.remote, w.sources
	w.remote, w.sources = fresh, sources
	if err := w.save(state); err != nil {
		w.remote, w.sources = previousRemote, previousSources
		return err
	}
	w.cwd, w.mounts = state.Cwd, state.Mounts
	return nil
}

// errTooLarge reports that an import would exceed the --max-import limit.
var errTooLarge = errors.New("import too large")

// mount mounts source at p in state: a GitHub repository, or a host
// directory imported into r as a new repository.
func (w *workspace) mount(ctx context.Context, r *remote, state *vfs.State, p, source string, budget *int64) error {
	// The remote file records the source.
	r.changed = true
	if strings.HasPrefix(source, gitHubPrefix) {
		return w.mountGitHub(ctx, state, p, source)
	}
	files, size, err := readTree(source, *budget, w.ownFile)
	if errors.Is(err, errTooLarge) {
		return fmt.Errorf("mount %s: the imported directories hold more than the %d MiB limit; mount a smaller directory or raise --max-import", p, w.maxImport>>20)
	}
	if err != nil {
		return fmt.Errorf("mount %s: %w", p, err)
	}
	*budget -= size
	id, err := r.SeedFiles(p, mountBranch, files)
	if err != nil {
		return fmt.Errorf("mount %s: %w", p, err)
	}
	state.Mounts[p] = vfs.Mount{Provider: providerName, Repository: p, Commit: id, Branch: mountBranch}
	return nil
}

// ownFile reports whether p, a path with symlinks resolved, is the state
// file, the remote file, the history file, or one of their temporary files.
func (w *workspace) ownFile(p string) bool {
	if filepath.Dir(p) != w.stateDir {
		return false
	}
	name, base := filepath.Base(p), filepath.Base(w.statePath)
	return name == base || name == base+remoteSuffix || name == base+historySuffix || strings.HasPrefix(name, base+".") && strings.HasSuffix(name, ".tmp")
}

// readTree reads the files under dir, skipping .git and the paths that skip
// reports. Regular files keep their executable bit and symbolic links are
// imported as links. It fails once the files exceed limit bytes.
func readTree(dir string, limit int64, skip func(string) bool) ([]scm.Change, int64, error) {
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
		if d.IsDir() || skip(p) {
			return nil
		}
		var file scm.Change
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			file = scm.Change{Data: []byte(target), Mode: fs.ModeSymlink | 0o777}
		case d.Type().IsRegular():
			info, err := d.Info()
			if err != nil {
				return err
			}
			if total+info.Size() > limit {
				return errTooLarge
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			file = scm.Change{Data: data}
			if info.Mode()&0o111 != 0 {
				file.Mode = 0o755
			}
		default:
			return nil
		}
		if total += int64(len(file.Data)); total > limit {
			return errTooLarge
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		file.Path = filepath.ToSlash(rel)
		files = append(files, file)
		return nil
	})
	return files, total, err
}

// freshState is the service's default workspace: / with writable /scratch
// and /tmp directories.
func freshState() *vfs.State {
	state := vfs.NewState()
	for _, p := range []string{"/scratch", "/tmp"} {
		state.Overlay[p] = vfs.Node{Kind: vfs.Dir}
	}
	return state
}

// readState reads a state file. It returns nil without an error when the
// file is missing or empty.
func readState(name string) (*vfs.State, error) {
	data, err := readIfPresent(name)
	if data == nil || err != nil {
		return nil, err
	}
	state, err := vfs.DecodeState(data, agentfs.DefaultMaxStateBytes)
	if err != nil {
		return nil, fmt.Errorf("%s is not an AgentFS state file (%v). Choose another --state file or remove it", name, err)
	}
	return state, nil
}

// readRemote reads a remote file. It returns nil without an error when the
// file is missing or empty.
func readRemote(name string) (*remoteFile, error) {
	data, err := readIfPresent(name)
	if data == nil || err != nil {
		return nil, err
	}
	var saved remoteFile
	err = json.Unmarshal(data, &saved)
	if err == nil && saved.Repositories == nil {
		err = errors.New("no repositories")
	}
	if err != nil {
		return nil, fmt.Errorf("%s is not an AgentFS remote file (%v). Choose another --state file or remove it", name, err)
	}
	return &saved, nil
}

// readIfPresent returns nil data for a missing or blank file. Any other
// failure to read it is an error.
func readIfPresent(name string) ([]byte, error) {
	data, err := os.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil || len(bytes.TrimSpace(data)) == 0 {
		return nil, err
	}
	return data, nil
}

// checkWritable fails unless the state file's directory accepts new files
// and neither the state nor the remote file is read-only.
func checkWritable(statePath string) error {
	dir := filepath.Dir(statePath)
	tmp, err := os.CreateTemp(dir, filepath.Base(statePath)+".*.tmp")
	if err != nil {
		return fmt.Errorf("cannot write the state file %s: %w", statePath, cause(err))
	}
	tmp.Close()
	os.Remove(tmp.Name())
	for _, name := range []string{statePath, statePath + remoteSuffix} {
		info, err := os.Stat(name)
		switch {
		case err == nil && !info.Mode().IsRegular():
			return fmt.Errorf("%s is not a regular file", name)
		case err == nil && info.Mode().Perm()&0o200 == 0:
			return fmt.Errorf("%s is read-only", name)
		}
	}
	return nil
}

// cause strips the path from a path error, such as a temporary file's name.
func cause(err error) error {
	if pathErr, ok := errors.AsType[*fs.PathError](err); ok {
		return pathErr.Err
	}
	return err
}

// run executes one script after a script that ended with status. A nonzero
// status without an error is the script's own result, and exited reports
// that it ran exit. An error means the state could not be loaded, run or
// saved. The state is never saved after an error, including cancellation.
func (w *workspace) run(ctx context.Context, script string, status int, stdout, stderr io.Writer) (_ int, exited bool, _ error) {
	state, err := readState(w.statePath)
	if err == nil && state == nil {
		err = fmt.Errorf("the state file %s is missing; %s", w.statePath, w.startOver)
	}
	if err == nil {
		err = w.reloadRemote()
	}
	if err == nil {
		err = w.checkMounts(state, w.startOver)
	}
	var providers map[string]scm.Provider
	if err == nil {
		providers, err = w.providers(ctx, w.remote, state)
	}
	var fsys *vfs.FS
	if err == nil {
		fsys, err = vfs.Open(state, providers)
	}
	if err != nil {
		w.cwd = "?"
		return 1, false, err
	}
	w.cwd = state.Cwd
	// As in the service, commits made by one script share a timestamp.
	status, exited, err = w.engine.RunNext(scm.WithCommitTime(ctx, time.Now().UTC()), fsys, script, status, stdout, stderr)
	if ctx.Err() != nil {
		return 130, false, ctx.Err()
	}
	switch {
	case errors.Is(err, shell.ErrExecutionLimit):
		status = 1
		fmt.Fprintf(stderr, "exec: %v\n", err)
	case errors.Is(err, shell.ErrIntermediateLimit):
		status = 1
		fmt.Fprintln(stderr, "exec: pipeline, substitution, or redirected output exceeded its buffer limit. Narrow the command or page its direct output.")
	case err != nil:
		return 1, false, err
	}
	if err := w.save(state); errors.Is(err, vfs.ErrStateTooLarge) {
		fmt.Fprintf(stderr, "exec: %v. The previous workspace snapshot is still current.\n", err)
		return 1, exited, nil
	} else if err != nil {
		return 1, false, err
	}
	w.cwd, w.mounts = state.Cwd, state.Mounts
	return status, exited, nil
}

// save prunes and encodes state with the service's default limit, as the
// service does, and writes the remote file if it changed, then the state
// file. A state over the limit fails with vfs.ErrStateTooLarge before
// either file is written.
func (w *workspace) save(state *vfs.State) error {
	state.Prune()
	data, err := vfs.EncodeState(state, agentfs.DefaultMaxStateBytes)
	if errors.Is(err, vfs.ErrStateTooLarge) {
		return fmt.Errorf("%w (%d bytes)", err, agentfs.DefaultMaxStateBytes)
	} else if err != nil {
		return err
	}
	if w.remote.changed {
		saved, err := json.Marshal(remoteFile{Sources: w.sources, Repositories: w.remote.Memory})
		if err != nil {
			return err
		}
		if err := writeFileAtomic(w.remotePath(), saved); err != nil {
			return err
		}
		w.remote.changed, w.loaded = false, stamp(w.remotePath())
	}
	return writeFileAtomic(w.statePath, data)
}

// writeFileAtomic replaces name with data through a temporary file and a
// rename, so an interrupted write never leaves a partial file. A replaced
// file keeps its permissions; a new one is private to the user.
func writeFileAtomic(name string, data []byte) error {
	mode := fs.FileMode(0o600)
	if info, err := os.Stat(name); err == nil {
		mode = info.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(name), filepath.Base(name)+".*.tmp")
	if err != nil {
		return fmt.Errorf("cannot save %s: %w", name, cause(err))
	}
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), mode)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), name)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("cannot save %s: %w", name, cause(err))
	}
	return nil
}
