package gh

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// safetyCase is one gh script run by TestNoHostProcessFileOrEnvironmentAccess.
// setup prepares the fake GitHub and runs in a fresh environment before the
// script, once for the clean run and once for the hostile run.
type safetyCase struct {
	name   string
	setup  func(e *testEnv)
	script string
}

// foundationSafetyCases cover the shared framework. Each group extends its
// own table in gh_safety_cases_<group>_test.go.
var foundationSafetyCases = []safetyCase{
	{name: "help", script: "gh; gh help; gh pr --help; gh help formatting"},
	{name: "version", script: "gh --version; gh version"},
	{name: "auth status", script: "gh auth status"},
	{name: "auth token refused", script: "gh auth token; gh auth status --show-token"},
	{name: "credential commands refused", script: "gh auth login --with-token < /dev/null; gh auth setup-git; gh auth refresh"},
	{name: "unknown command", script: "gh frobnicate; gh pr frobnicate; gh --frobnicate"},
	{name: "unsupported commands", script: "gh browse; gh extension list; gh codespace list; gh repo clone octo/hello; gh alias list; gh config get editor"},
	{name: "unauthorized repository", script: "gh pr list -R evil/repo; gh issue list -R https://evil.example/evil/repo"},
	{name: "outside a mount", script: "cd / && gh pr list; cd /plain && gh issue list"},
	{name: "env in jq", script: "gh __test-export --json number --jq '[env, $ENV, (try input catch .)]'"},
	{name: "jq bomb", script: "gh __test-export --json number --jq '[range(1e9)]'"},
	{name: "template", script: "gh __test-export --json number,title --template '{{range .}}{{tablerow .number .title}}{{end}}'"},
	{name: "web and editor refused", script: "gh __test-export --web; gh __test-export --editor"},
}

func allSafetyCases() []safetyCase {
	return slices.Concat(foundationSafetyCases, safetyCasesPRRead, safetyCasesPRWrite, safetyCasesIssue,
		safetyCasesRepo, safetyCasesRun, safetyCasesAPI)
}

type fileState struct {
	size  int64
	mode  fs.FileMode
	mtime int64
	sum   [32]byte
}

func snapshotTree(t *testing.T, root string) map[string]fileState {
	t.Helper()
	out := map[string]fileState{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		st := fileState{size: info.Size(), mode: info.Mode(), mtime: info.ModTime().UnixNano()}
		if d.Type().IsRegular() {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			st.sum = sha256.Sum256(data)
		}
		out[p] = st
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

type safetyResult struct {
	output   string
	requests []string
}

func runSafetyCases(t *testing.T, cases []safetyCase) []safetyResult {
	t.Helper()
	results := make([]safetyResult, len(cases))
	for i, c := range cases {
		e := newTestEnv(t)
		if c.setup != nil {
			c.setup(e)
		}
		e.server.ResetRequests()
		stdout, stderr, code := e.run(c.script)
		results[i].output = fmt.Sprintf("%s\n-> %d\n%s\n%s", c.script, code, stdout, stderr)
		for _, r := range e.server.Requests() {
			headers := make([]string, 0, len(r.Header))
			for name, values := range r.Header {
				headers = append(headers, name+"="+strings.Join(values, ","))
			}
			slices.Sort(headers)
			results[i].requests = append(results[i].requests, fmt.Sprintf("%s %s %s?%s %s %q", r.Method, r.Host, r.Path, r.Query.Encode(), strings.Join(headers, ";"), r.Body))
		}
	}
	return results
}

// TestNoHostProcessFileOrEnvironmentAccess runs every case with a hostile
// host environment: tripwire executables for git, gh, shells, pagers,
// browsers and editors on PATH; gh configuration files that would redirect
// the API host or supply another token; and GH_*, GITHUB_*, proxy, HOME
// and XDG variables. It asserts that no process is spawned (kqueue
// NOTE_FORK/NOTE_EXEC on darwin, tripwire markers everywhere), that the
// planted trees are unchanged, and that output and requests are identical to
// a clean environment and carry no planted value.
func TestNoHostProcessFileOrEnvironmentAccess(t *testing.T) {
	cases := allSafetyCases()
	root := t.TempDir()
	marker := filepath.Join(root, "tripwire-fired")
	bin := filepath.Join(root, "bin")
	tripwire := "#!/bin/sh\necho \"$0 $*\" >> " + marker + "\n"
	gitTripwire := filepath.Join(bin, "git")
	for _, name := range []string{"git", "gh", "sh", "bash", "zsh", "env", "curl", "ssh", "less", "more", "pager",
		"tripwire-pager", "open", "xdg-open", "wslview", "vi", "vim", "nano", "tripwire-editor", "tripwire-browser"} {
		writeTestFile(t, filepath.Join(bin, name), tripwire, 0o755)
	}

	clean := runSafetyCases(t, cases)

	// The watcher must detect a spawned tripwire, or the check is vacuous.
	if forkWatchAvailable {
		stop := watchForks(t)
		if err := exec.Command(gitTripwire).Run(); err != nil {
			t.Fatal(err)
		}
		if stop() == 0 {
			t.Fatal("fork watcher missed a spawned process")
		}
	} else if err := exec.Command(gitTripwire).Run(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatalf("control tripwire did not fire: %v", err)
	}

	ghDir := filepath.Join(root, "ghconfig")
	home := filepath.Join(root, "home")
	hosts := "github.com:\n    oauth_token: tripwire-hosts-token\n    api_host: tripwire.example\n    user: tripwire\n    git_protocol: ssh\n"
	config := "pager: tripwire-pager\nbrowser: tripwire-browser\neditor: tripwire-editor\nhttp_unix_socket: " +
		filepath.Join(root, "tripwire.sock") + "\nprompt: enabled\naliases:\n    co: '!tripwire'\n"
	for _, dir := range []string{ghDir, filepath.Join(home, ".config", "gh"), filepath.Join(root, "xdg-config", "gh")} {
		writeTestFile(t, filepath.Join(dir, "hosts.yml"), hosts, 0o600)
		writeTestFile(t, filepath.Join(dir, "config.yml"), config, 0o600)
	}
	writeTestFile(t, filepath.Join(home, ".gitconfig"), "[core]\n\tpager = tripwire-pager\n[credential]\n\thelper = !tripwire\n", 0o600)
	writeTestFile(t, filepath.Join(home, ".netrc"), "machine api.github.com login tripwire password tripwire-netrc\n", 0o600)
	for _, dir := range []string{"xdg-cache", "xdg-state", "xdg-data", "tmp"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, value := range map[string]string{
		"PATH": bin, "HOME": home, "TMPDIR": filepath.Join(root, "tmp"), "GH_CONFIG_DIR": ghDir,
		"XDG_CONFIG_HOME": filepath.Join(root, "xdg-config"), "XDG_CACHE_HOME": filepath.Join(root, "xdg-cache"),
		"XDG_STATE_HOME": filepath.Join(root, "xdg-state"), "XDG_DATA_HOME": filepath.Join(root, "xdg-data"),
		"GH_TOKEN": "tripwire-env-token", "GITHUB_TOKEN": "tripwire-env-token", "GH_ENTERPRISE_TOKEN": "tripwire-env-token",
		"GITHUB_ENTERPRISE_TOKEN": "tripwire-env-token", "GH_HOST": "tripwire.example", "GH_REPO": "tripwire/tripwire",
		"GH_DEBUG": "api", "DEBUG": "1", "GH_PAGER": "tripwire-pager", "PAGER": "tripwire-pager",
		"GH_BROWSER": "tripwire-browser", "BROWSER": "tripwire-browser", "GH_EDITOR": "tripwire-editor",
		"EDITOR": "tripwire-editor", "VISUAL": "tripwire-editor", "GIT_EDITOR": "tripwire-editor",
		"GH_FORCE_TTY": "1", "CLICOLOR_FORCE": "1", "GLAMOUR_STYLE": "dark", "GH_MDWIDTH": "5", "TERM": "xterm-256color",
		"GH_PROMPT_DISABLED": "", "GH_SPINNER_DISABLED": "", "GH_ACCESSIBLE_PROMPTER": "1", "GH_TELEMETRY": "1",
		"GH_NO_UPDATE_NOTIFIER": "", "NO_COLOR": "", "GIT_DIR": filepath.Join(root, "tripwire-git"),
		"HTTPS_PROXY": "http://tripwire.example:1", "HTTP_PROXY": "http://tripwire.example:1",
		"ALL_PROXY": "http://tripwire.example:1", "SSL_CERT_FILE": filepath.Join(root, "tripwire.pem"),
		"JQ_LIBRARY_PATH": filepath.Join(root, "tripwire-jq"), "TZ": "Pacific/Chatham", "LANG": "tr_TR.UTF-8",
	} {
		t.Setenv(name, value)
	}
	before := snapshotTree(t, root)

	stop := watchForks(t)
	hostile := runSafetyCases(t, cases)
	if n := stop(); n != 0 {
		t.Errorf("host process events while running gh: %d", n)
	}
	if data, err := os.ReadFile(marker); err == nil {
		t.Errorf("tripwire executed: %s", data)
	}
	after := snapshotTree(t, root)
	for p, st := range after {
		if old, ok := before[p]; !ok || old != st {
			t.Errorf("host file created or changed: %s", p)
		}
	}
	for p := range before {
		if _, ok := after[p]; !ok {
			t.Errorf("host file removed: %s", p)
		}
	}
	requests := 0
	for i := range cases {
		if clean[i].output != hostile[i].output {
			t.Errorf("%s: host environment changed the result:\nclean:   %q\nhostile: %q", cases[i].name, clean[i].output, hostile[i].output)
		}
		if !slices.Equal(clean[i].requests, hostile[i].requests) {
			t.Errorf("%s: host environment changed the requests:\nclean:   %q\nhostile: %q", cases[i].name, clean[i].requests, hostile[i].requests)
		}
		for _, r := range hostile[i].requests {
			requests++
			if strings.Contains(r, "tripwire") {
				t.Errorf("%s: request carried a planted value: %s", cases[i].name, r)
			}
		}
		if strings.Contains(hostile[i].output, "tripwire") || strings.Contains(hostile[i].output, "fake-github-token") {
			t.Errorf("%s: output leaked a planted value or the credential: %s", cases[i].name, hostile[i].output)
		}
	}
	if os.Getenv("AGENTFS_GH_DUMP") != "" {
		for _, r := range clean {
			t.Log(r.output)
		}
	}
	t.Logf("checked %d cases, %d requests, fork watch=%v", len(cases), requests, forkWatchAvailable)
}

func writeTestFile(t *testing.T, path, data string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}
