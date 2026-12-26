//go:build darwin || linux

// Package conformance compares reviewed, bounded command sequences with the
// native Unix utilities. Reference scripts are test source constants or use
// closed token catalogs. Never pass user input or fuzz bytes to the host shell.
package conformance

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/vfs"
)

const maxFixtureBytes = 128 << 10

type fixtureFile struct {
	name, data string
	mode       fs.FileMode
}

var fixtureFiles = []fixtureFile{
	{"a.txt", "alpha\nbeta\nalpha\n", 0644},
	{"b.txt", "beta\ngamma", 0644},
	{"empty", "", 0644},
	{"dir/a.txt", "delta\nalpha\n", 0644},
	{".hidden", "hidden\n", 0644},
	{"two words", "two words\n", 0644},
	{"bin/exe", "executable fixture\n", 0755},
}

var unixTools string

// Only the programs used by the reference cases appear on the shell's PATH.
// The shell receives its HOME and TMPDIR inside each case's private directory.
func TestMain(m *testing.M) {
	var err error
	unixTools, err = os.MkdirTemp("", "agentfs-oracle-tools-")
	if err != nil {
		panic(err)
	}
	for tool := range strings.FieldsSeq("ls find tree xargs echo cat head tail nl cut diff grep rg wc sort uniq mkdir rm mv cp sed gofmt touch tee seq printf timeout git") {
		exe, err := exec.LookPath(tool)
		if err != nil {
			if tool == "tree" || tool == "rg" || tool == "timeout" && runtime.GOOS == "darwin" {
				continue
			}
			panic(err)
		}
		if !filepath.IsAbs(exe) {
			panic("reference utility must have an absolute path")
		}
		if err := os.Symlink(exe, filepath.Join(unixTools, tool)); err != nil {
			panic(err)
		}
	}
	code := m.Run()
	if err := os.RemoveAll(unixTools); err != nil {
		panic(err)
	}
	os.Exit(code)
}

type fileState struct {
	Mode fs.FileMode
	Data string
}

type capture struct {
	data     bytes.Buffer
	overflow bool
}

func (b *capture) Write(p []byte) (int, error) {
	if len(p) > maxFixtureBytes-b.data.Len() {
		b.overflow = true
		return 0, errors.New("test output exceeded 128 KiB")
	}
	return b.data.Write(p)
}

// boundOracleProcess lets the command deadline stop descendants as well as
// the parent. WaitDelay also bounds cleanup of inherited output pipes.
func boundOracleProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = time.Second
}

func compare(t *testing.T, script string) {
	t.Helper()
	compareWith(t, script, script, nil)
}

// compareWith permits an explicit platform spelling or a presentation-only
// normalizer at a case's call site. All other observations use the same oracle.
func compareWith(t *testing.T, script, reference string, normalize func(string) string) {
	t.Helper()
	compareFixtures(t, script, reference, normalize, false)
}

func compareLinks(t *testing.T, script string) {
	t.Helper()
	compareFixtures(t, script, script, nil, true)
}

var fixtureDirs = []string{"", "dir", "dir/sub", "bin", "emptydir"}
var fixtureLinks = map[string]string{"dir/link": "../a.txt", "dir/dangling": "none"}

func compareFixtures(t *testing.T, script, reference string, normalize func(string) string, links bool, extraFiles ...fixtureFile) {
	t.Helper()
	runOracle(t, oracleCase{script: script, reference: reference, normalize: normalize, links: links, files: extraFiles})
}

// extraFile is a case-specific fixture added beside the shared fixtures.
type extraFile = fixtureFile

// oracleCase describes one native-versus-virtual comparison. files adds
// case-specific fixtures (mode 0644 unless set). exactStatus requires the
// same exit status rather than only the same success or failure; use it only
// where GNU and BSD agree on the code, such as grep's 0/1/2 or 127 for an
// unknown command. scratchOnly skips the mounted repository variant, for
// behavior that depends on being outside a Git repository, such as rg's
// handling of .gitignore files. utf8 runs the reference in a UTF-8 locale
// (C.UTF-8 on Linux, en_US.UTF-8 on macOS) instead of the C locale, for
// character semantics that AgentFS models on UTF-8 text.
type oracleCase struct {
	script, reference string
	normalize         func(string) string
	links             bool
	files             []extraFile
	exactStatus       bool
	// linuxMatrix compares exact diagnostics and status across cache states.
	linuxMatrix bool
	denied      string // unreadable native file and denied provider read
	linuxGit    bool   // run inside the reference fixture's real repository
	prime       bool   // require a complete recursive search before the script
	scratchOnly bool
	utf8        bool
	// bash runs the reference under /bin/bash instead of /bin/sh, for shell
	// language behavior where AgentFS follows bash and the POSIX-mode sh
	// (bash with xpg_echo on macOS, dash on Linux) differs, such as echo.
	// macOS ships bash 3.2 and Linux bash 5, so assert only what both agree on.
	bash bool
	// calls runs each element as a separate AgentFS exec call, persisting
	// and reopening the session state between calls, and the reference as
	// one script with the calls on separate lines. Use it only for calls
	// whose state carries over in both models: the directory, files,
	// variables, and functions.
	calls []string
}

// reopenState persists a session snapshot and reopens it, as a worker does
// between exec calls.
// snapshotLimit is the service's default state limit.
const snapshotLimit = 32 << 20

func reopenState(t *testing.T, fsys *vfs.FS, providers map[string]scm.Provider) *vfs.FS {
	t.Helper()
	fsys.State.Prune()
	encoded, err := vfs.EncodeState(fsys.State, snapshotLimit)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := vfs.DecodeState(encoded, snapshotLimit)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := vfs.Open(restored, providers)
	if err != nil {
		t.Fatal(err)
	}
	return reopened
}

// utf8Locale names a UTF-8 locale that each reference platform provides.
func utf8Locale() string {
	if runtime.GOOS == "darwin" {
		return "en_US.UTF-8"
	}
	return "C.UTF-8"
}

// compareStatus is compare with an exact exit status check.
func compareStatus(t *testing.T, script string) {
	t.Helper()
	runOracle(t, oracleCase{script: script, reference: script, exactStatus: true})
}

// compareFiles is compare with case-specific fixtures and an exact exit
// status check.
func compareFiles(t *testing.T, script string, files ...extraFile) {
	t.Helper()
	runOracle(t, oracleCase{script: script, reference: script, files: files, exactStatus: true})
}

func (c oracleCase) allFiles() []extraFile {
	all := make([]fixtureFile, 0, len(fixtureFiles)+len(c.files))
	for _, f := range fixtureFiles {
		all = append(all, f)
	}
	for _, f := range c.files {
		if f.mode == 0 {
			f.mode = 0644
		}
		all = append(all, f)
	}
	return all
}

func runOracle(t *testing.T, c oracleCase) {
	t.Helper()
	script, reference, normalize, links := c.script, c.reference, c.normalize, c.links
	if len(c.calls) > 0 && script == "" {
		script = strings.Join(c.calls, "\n")
	}
	if reference == "" {
		reference = script
	}
	if c.prime {
		const prepare = "rg -l gamma . >/dev/null || exit 99; "
		script, reference = prepare+script, prepare+reference
	}
	files := c.allFiles()
	for _, tool := range []string{"rg", "tree"} {
		for token := range strings.FieldsSeq(reference) {
			if token == tool {
				if _, err := os.Stat(filepath.Join(unixTools, tool)); os.IsNotExist(err) {
					t.Skipf("optional reference utility %s is unavailable", tool)
				}
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	base := t.TempDir()
	root := filepath.Join(base, "work")
	for _, dir := range fixtureDirs {
		p := filepath.Join(root, dir)
		if err := os.MkdirAll(p, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range files {
		p := filepath.Join(root, f.name)
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		// Parent modes must not depend on the developer's umask.
		for dir := filepath.Dir(p); dir != root; dir = filepath.Dir(dir) {
			if err := os.Chmod(dir, 0755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(p, []byte(f.data), f.mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, f.mode); err != nil {
			t.Fatal(err)
		}
	}
	if links {
		for name, target := range fixtureLinks {
			if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
				t.Fatal(err)
			}
		}
	}

	var archive oracleArchive
	if c.linuxMatrix {
		archive = archiveFixture(t, ctx, base, root, c.linuxGit)
	}
	if c.denied != "" {
		if os.Geteuid() == 0 {
			t.Skip("permission oracle requires a non-root user")
		}
		if err := os.Chmod(filepath.Join(root, c.denied), 0); err != nil {
			t.Fatal(err)
		}
	}
	var wantOut, wantErr capture
	cwd, err := os.Create(filepath.Join(base, "final-cwd"))
	if err != nil {
		t.Fatal(err)
	}
	defer cwd.Close()
	// An EXIT trap reports the final directory, so a case may end the script
	// with exit or set -e and keep its exit status.
	// Limit a reference process's output files to at most 256 KiB (the
	// shell's -f unit is 512 or 1024 bytes). A fresh process group lets the
	// deadline stop pipeline children as well as the parent.
	shellPath := "/bin/sh"
	if c.bash || c.linuxMatrix {
		shellPath = "/bin/bash"
	}
	// Install the trap before parsing possibly invalid syntax. The Linux
	// matrix uses valid scripts and preserves their original line numbers.
	setup := "ulimit -c 0 && ulimit -f 256 && ulimit -t 3 || exit 125; umask 022; trap 'command pwd >&3' EXIT"
	args := []string{"-c", setup + "\n" + reference}
	if c.linuxMatrix {
		args = []string{"-c", setup + "; " + reference, "bash"}
		// An embedding test runner may ignore SIGPIPE. Bash preserves
		// that inherited setting, changing the observable pipefail status.
		if signal.Ignored(syscall.SIGPIPE) {
			args = append([]string{"--default-signal=PIPE", shellPath}, args...)
			shellPath = "/usr/bin/env"
		}
	}
	cmd := oracleCommand(t, ctx, base, shellPath, args...)
	cmd.Dir = root
	locale := "C"
	if c.utf8 {
		locale = utf8Locale()
	}
	cmd.Env = []string{"PATH=" + unixTools, "HOME=" + base, "TMPDIR=" + base, "LC_ALL=" + locale, "TZ=UTC", "TERM=dumb", "RIPGREP_CONFIG_PATH="}
	if c.linuxGit {
		cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_DIR="+filepath.Join(base, "git"), "GIT_WORK_TREE="+root)
	}
	cmd.ExtraFiles = []*os.File{cwd}
	cmd.Stdout, cmd.Stderr = &wantOut, &wantErr
	boundOracleProcess(cmd)
	err = cmd.Run()
	wantStatus := 0
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() < 0 || ctx.Err() != nil {
			t.Fatalf("reference execution failed: %v", err)
		}
		wantStatus = exit.ExitCode()
	}
	if wantStatus == 125 || wantOut.overflow || wantErr.overflow {
		t.Fatal("reference exceeded limits or could not initialize")
	}
	cwdData, err := os.ReadFile(cwd.Name())
	if err != nil {
		t.Fatal(err)
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	rewrite := func(s string) string {
		s = strings.ReplaceAll(s, resolvedRoot, "/work")
		return strings.ReplaceAll(s, root, "/work")
	}
	wantCwd := rewrite(strings.TrimSuffix(string(cwdData), "\n"))
	if wantCwd != "/work" && !strings.HasPrefix(wantCwd, "/work/") {
		t.Fatalf("reference left the fixture or failed to report its cwd: %q", wantCwd)
	}
	if c.denied != "" {
		// Restore the fixture for the independent tree comparison.
		if err := os.Chmod(filepath.Join(root, c.denied), 0644); err != nil {
			t.Fatal(err)
		}
	}
	wantTree := make(map[string]fileState)
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == root {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		node := fileState{Mode: info.Mode()}
		if len(wantTree) >= 128 || info.Size() > maxFixtureBytes {
			return errors.New("fixture exceeded its size limit")
		}
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			node.Data = string(data)
		} else if info.Mode().Type() == fs.ModeSymlink {
			node.Mode = fs.ModeSymlink
			node.Data, err = os.Readlink(p)
			if err != nil {
				return err
			}
		} else if !info.IsDir() {
			return fmt.Errorf("unexpected fixture type at %s", rel)
		}
		wantTree[filepath.ToSlash(rel)] = node
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Reuse the same independent Unix observation for a scratch filesystem and a
	// pinned repository with an overlay. Reopen each resulting snapshot
	// before walking, so a passing case also checks worker-to-worker recovery.
	modes := []string{"scratch", "mounted"}
	if c.linuxMatrix {
		modes = append(modes, "cold", "warm", "evicted")
	}
	for _, mode := range modes {
		mounted := mode != "scratch"
		if mounted && c.scratchOnly || !mounted && (c.linuxGit || c.denied != "") {
			continue
		}
		virtual, providers := virtualFixtureFiles(t, ctx, mounted, links, files)
		if mode != "scratch" && mode != "mounted" {
			archive.install(t, ctx, mode, virtual, providers, c.prime)
		}
		if c.denied != "" {
			providers["fixture"] = deniedFile{providers["fixture"], c.denied}
		}
		virtual.State.Env["LC_ALL"] = locale
		var gotOut, gotErr capture
		calls := c.calls
		if len(calls) == 0 {
			calls = []string{script}
		}
		var gotStatus int
		for i, call := range calls {
			if i > 0 {
				virtual = reopenState(t, virtual, providers)
			}
			var err error
			gotStatus, err = shell.New().Run(ctx, virtual, call, &gotOut, &gotErr)
			if err != nil || gotOut.overflow || gotErr.overflow {
				t.Fatalf("virtual execution failed: %v", err)
			}
		}
		want, got := rewrite(wantOut.data.String()), gotOut.data.String()
		if normalize != nil {
			want, got = normalize(want), normalize(got)
		}
		statusDiffers := (gotStatus == 0) != (wantStatus == 0) || (c.exactStatus && gotStatus != wantStatus)
		diagnosticDiffers := (wantErr.data.Len() > 0) != (gotErr.data.Len() > 0)
		if c.linuxMatrix {
			diagnosticDiffers = rewrite(wantErr.data.String()) != gotErr.data.String()
			statusDiffers = gotStatus != wantStatus
		}
		if got != want || statusDiffers || diagnosticDiffers || virtual.State.Cwd != wantCwd {
			t.Errorf("mode=%s %q\nUnix:    status=%d stdout=%q stderr=%q cwd=%q\nAgentFS: status=%d stdout=%q stderr=%q cwd=%q", mode, script, wantStatus, want, wantErr.data.String(), wantCwd, gotStatus, got, gotErr.data.String(), virtual.State.Cwd)
		}
		virtual.State.Prune()
		encoded, err := vfs.EncodeState(virtual.State, snapshotLimit)
		if err != nil {
			t.Fatal(err)
		}
		restored, err := vfs.DecodeState(encoded, snapshotLimit)
		if err != nil {
			t.Fatal(err)
		}
		if c.denied != "" {
			providers["fixture"] = providers["fixture"].(deniedFile).Provider
		}
		fsys, err := vfs.Open(restored, providers)
		if err != nil {
			t.Fatal(err)
		}
		checkTree(t, ctx, fsys, script, wantTree)
	}
}

func virtualFixture(t *testing.T, ctx context.Context, mounted, links bool, extraFiles ...fixtureFile) (*vfs.FS, map[string]scm.Provider) {
	t.Helper()
	return virtualFixtureFiles(t, ctx, mounted, links, oracleCase{files: extraFiles}.allFiles())
}

func virtualFixtureFiles(t *testing.T, ctx context.Context, mounted, links bool, fixture []extraFile) (*vfs.FS, map[string]scm.Provider) {
	t.Helper()
	state := vfs.NewState()
	var providers map[string]scm.Provider
	if mounted {
		repo := scm.NewMemory()
		files := make(map[string][]byte)
		for _, f := range fixture {
			files[f.name] = []byte(f.data)
		}
		id, err := repo.Seed("fixture", "main", files)
		if err != nil {
			t.Fatal(err)
		}
		var changes []scm.Change
		for _, f := range fixture {
			if f.mode != 0644 {
				changes = append(changes, scm.Change{Path: f.name, Data: []byte(f.data), Mode: f.mode})
			}
		}
		if links {
			for name, target := range fixtureLinks {
				changes = append(changes, scm.Change{Path: name, Data: []byte(target), Mode: fs.ModeSymlink | 0777})
			}
		}
		id, err = repo.Publish(ctx, "fixture", "main", id, changes, "Set fixture modes")
		if err != nil {
			t.Fatal(err)
		}
		providers = map[string]scm.Provider{"fixture": repo}
		state.Mounts["/work"] = vfs.Mount{Provider: "fixture", Repository: "fixture", Commit: id, Branch: "main"}
	}
	fsys, err := vfs.Open(state, providers)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range fixtureDirs {
		if err := fsys.Mkdir(ctx, path.Join("/work", dir), true); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range fixture {
		// Git stores just the executable bit of a regular file. Represent
		// other fixture permissions as private changes, so restoring an
		// archive cannot silently reset e.g. a read-only destination.
		if mounted && (f.mode == 0644 || f.mode == 0755) {
			continue
		}
		name := path.Join("/work", f.name)
		if !mounted {
			if err := fsys.Mkdir(ctx, path.Dir(name), true); err != nil {
				t.Fatal(err)
			}
		}
		if err := fsys.WriteFileMode(ctx, name, []byte(f.data), f.mode); err != nil {
			t.Fatal(err)
		}
	}
	if !mounted && links {
		for name, target := range fixtureLinks {
			if err := fsys.WriteLink(ctx, path.Join("/work", name), []byte(target), fs.ModeSymlink|0777); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := fsys.Chdir(ctx, "/work"); err != nil {
		t.Fatal(err)
	}
	return fsys, providers
}

// requireUnchangedFailure checks an intentional virtual contract directly
// when a native utility supports different semantics for the same operation.
func requireUnchangedFailure(t *testing.T, script string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for _, mounted := range []bool{false, true} {
		fsys, _ := virtualFixture(t, ctx, mounted, false)
		before := fsys.State.Clone()
		var out, diag capture
		status, err := shell.New().Run(ctx, fsys, script, &out, &diag)
		if err != nil || status == 0 || out.data.Len() != 0 || diag.data.Len() == 0 || !reflect.DeepEqual(before, fsys.State) {
			t.Fatalf("%q mounted=%v: want a diagnostic and unchanged state, got status %d, error %v, stdout %q, stderr %q", script, mounted, status, err, out.data.String(), diag.data.String())
		}
	}
}

func checkTree(t *testing.T, ctx context.Context, virtual *vfs.FS, script string, wantTree map[string]fileState) {
	t.Helper()
	gotTree := make(map[string]fileState)
	var walk func(string)
	walk = func(rel string) {
		children, err := virtual.ReadDir(ctx, path.Join("/work", rel))
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range children {
			child := path.Join(rel, entry.Name)
			node := fileState{Mode: entry.Mode}
			if len(gotTree) >= 128 {
				t.Fatal("virtual fixture exceeded entry limit")
			}
			if entry.Mode.IsRegular() || entry.Mode.Type() == fs.ModeSymlink {
				data, err := virtual.ReadBlob(ctx, path.Join("/work", child))
				if err != nil {
					t.Fatal(err)
				}
				node.Data = string(data)
				if entry.Mode.Type() == fs.ModeSymlink {
					node.Mode = fs.ModeSymlink
				}
			}
			gotTree[child] = node
			if entry.Mode.IsDir() {
				walk(child)
			}
		}
	}
	walk("")
	if !reflect.DeepEqual(gotTree, wantTree) {
		for p, want := range wantTree {
			if got, ok := gotTree[p]; !ok || got != want {
				t.Errorf("%q: path %q Unix=%+v AgentFS=%+v present=%v", script, p, want, got, ok)
			}
		}
		for p, got := range gotTree {
			if _, ok := wantTree[p]; !ok {
				t.Errorf("%q: unexpected AgentFS path %q %+v", script, p, got)
			}
		}
	}
}
