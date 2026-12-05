package github_test

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/internal/fakegithub"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/github"
	"github.com/Suhaibinator/AgentFS/scm/snapshot"
	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/vfs"
)

type archiveTransport func(*http.Request) (*http.Response, error)

func (f archiveTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// gitFixture is a repository built by git, served by the GitHub fake's Git
// data endpoints and as the tarball that git archive writes.
type gitFixture struct {
	commit, tree string
	tarball      []byte
	// listing is the whole tree by path, as GitHub answers a recursive
	// tree request.
	listing []map[string]string
}

// serveGitRepo commits files and submodules (path to commit ID) with git and
// registers the commit, its trees, its blobs and its tarball redirect with
// server as octo/hello.
func serveGitRepo(t *testing.T, server *fakegithub.Server, files, submodules map[string]string) gitFixture {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git unavailable")
	}
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(git, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
		body, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return string(body)
	}
	run("init", "--object-format=sha1")
	for name, data := range files {
		full := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run("add", "-A", "-f")
	for name, commit := range submodules {
		run("update-index", "--add", "--cacheinfo", "160000,"+commit+","+name)
	}
	run("-c", "user.name=Test", "-c", "user.email=test@example.test", "commit", "-m", "fixture")
	fixture := gitFixture{
		commit: strings.TrimSpace(run("rev-parse", "HEAD")),
		tree:   strings.TrimSpace(run("rev-parse", "HEAD^{tree}")),
	}
	fixture.tarball = []byte(run("archive", "--format=tar.gz", "--prefix=octo-hello-"+fixture.commit[:7]+"/", "HEAD"))

	const api = "/repos/octo/hello"
	body := func(v any) string {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	server.SetAPIFixture(api+"/git/commits/"+fixture.commit, fakegithub.APIFixture{
		Body: body(map[string]any{"sha": fixture.commit, "tree": map[string]string{"sha": fixture.tree}}),
	})
	server.SetAPIFixture(api+"/tarball/"+fixture.commit, fakegithub.APIFixture{
		Status: http.StatusFound,
		Header: http.Header{"Location": {"https://codeload.github.com/octo/hello/legacy.tar.gz/" + fixture.commit}},
	})
	// Each tree alone, and the whole tree by path in one answer.
	trees := map[string][]map[string]string{"": {}}
	ids := map[string]string{"": fixture.tree}
	for line := range strings.SplitSeq(strings.TrimSuffix(run("ls-tree", "-r", "-t", "HEAD"), "\n"), "\n") {
		meta, name, _ := strings.Cut(line, "\t")
		fields := strings.Fields(meta)
		entry := map[string]string{"path": name, "mode": fields[0], "type": fields[1], "sha": fields[2]}
		fixture.listing = append(fixture.listing, entry)
		dir, base := path.Split(name)
		dir = strings.TrimSuffix(dir, "/")
		trees[dir] = append(trees[dir], map[string]string{"path": base, "mode": fields[0], "type": fields[1], "sha": fields[2]})
		switch fields[1] {
		case "tree":
			ids[name], trees[name] = fields[2], []map[string]string{}
		case "blob":
			content := files[name]
			if blobID(content) != fields[2] {
				content = run("cat-file", "blob", fields[2])
			}
			server.SetAPIFixture(api+"/git/blobs/"+fields[2], fakegithub.APIFixture{
				Body: body(map[string]string{"encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(content))}),
			})
		}
	}
	for dir, entries := range trees {
		server.SetAPIFixture(api+"/git/trees/"+ids[dir], fakegithub.APIFixture{Body: body(map[string]any{"sha": ids[dir], "tree": entries, "truncated": false})})
	}
	server.SetAPIFixture(api+"/git/trees/"+fixture.tree+"?recursive=1", fakegithub.APIFixture{
		Body: body(map[string]any{"sha": fixture.tree, "tree": fixture.listing, "truncated": false}),
	})
	return fixture
}

func blobID(content string) string {
	return fmt.Sprintf("%x", sha1.Sum([]byte(fmt.Sprintf("blob %d\x00%s", len(content), content))))
}

// A recursive search reads one verified archive although the repository has
// submodules, which GitHub's tarball holds as empty directories, and
// export-ignore attributes, which make the tarball leave paths out. Before
// the snapshot reconciled these with the commit's tree, verification failed
// without a trace and the search read every file through the API.
func TestRecursiveSearchWithSubmodulesUsesArchive(t *testing.T) {
	const sources = 40
	plain := map[string]string{"README.md": "# hello\n", "vendor/README": "TODO vendored\n"}
	for i := range sources {
		plain[fmt.Sprintf("src/dir%d/file%d.c", i%4, i)] = fmt.Sprintf("int f%d(void); // TODO %d\n", i, i)
	}
	submodules := map[string]string{
		"vendor/oniguruma":  strings.Repeat("1", 40),
		"vendor/decNumber":  strings.Repeat("2", 40),
		"modules/deep/libx": strings.Repeat("3", 40),
		"src-old":           strings.Repeat("4", 40),
	}
	// What jqlang/jq has: export-ignore on Git's own files, and so a
	// directory that is empty in the tarball. docs is left out as a whole.
	ignored := map[string]string{
		".gitattributes":   ".gitattributes export-ignore\n.gitignore export-ignore\n/docs export-ignore\n",
		".gitignore":       "*.o\n",
		"build/.gitignore": "*\n",
		"docs/manual.md":   "TODO document\n",
	}
	for _, test := range []struct {
		name                string
		archive, attributes bool
	}{
		{"submodules", true, false},
		{"submodules and export-ignore", true, true},
		{"no archive", false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			files, leftOut, matches := maps.Clone(plain), 0, sources+1
			if test.attributes {
				maps.Copy(files, ignored)
				leftOut, matches = len(ignored), matches+1
			}
			server, provider := fakeForge(t)
			server.AddRepo("octo", "hello")
			fixture := serveGitRepo(t, server, files, submodules)
			downloads := 0
			err := provider.WithArchiveDownloads(github.ArchiveConfig{DownloadClient: &http.Client{Transport: archiveTransport(func(req *http.Request) (*http.Response, error) {
				downloads++
				if req.URL.Host != "codeload.github.com" || req.Header.Get("Authorization") != "" {
					t.Errorf("archive download from %s with credentials %q", req.URL.Host, req.Header.Get("Authorization"))
				}
				w := httptest.NewRecorder()
				w.Write(fixture.tarball)
				return w.Result(), nil
			})}})
			if err != nil {
				t.Fatal(err)
			}
			anyone := func(context.Context, string) error { return nil }
			var mounted scm.Provider = scm.NewCache(provider, 16<<20, anyone)
			var rejections []error
			if test.archive {
				mounted = snapshot.New(mounted, snapshot.Config{
					Authorize: anyone, FetchArchive: provider.FetchArchive,
					Rejected: func(_, _ string, err error) { rejections = append(rejections, err) },
				})
			}
			state := vfs.NewState()
			state.Mounts["/hello"] = vfs.Mount{Provider: "github", Repository: "octo/hello", Commit: fixture.commit, Branch: "main"}
			workspace, err := vfs.Open(state, map[string]scm.Provider{"github": mounted})
			if err != nil {
				t.Fatal(err)
			}
			run := func(script string) string {
				t.Helper()
				var out, stderr bytes.Buffer
				if code, err := shell.New().Run(context.Background(), workspace, script, &out, &stderr); err != nil || code != 0 || stderr.Len() != 0 {
					t.Fatalf("Run(%q) = %d, %v, stderr %q", script, code, err, stderr.String())
				}
				return out.String()
			}
			if got, want := strings.TrimSpace(run("grep -rn TODO /hello | wc -l")), fmt.Sprint(matches); got != want {
				t.Fatalf("matches = %s, want %s", got, want)
			}
			count := func(infix string) (n int) {
				for _, r := range server.Requests() {
					if strings.Contains(r.Path, infix) {
						n++
					}
				}
				return n
			}
			blobs, total := count("/git/blobs/"), len(server.Requests())
			if !test.archive {
				// The per-file path, for contrast: at least a request a file.
				if blobs != len(files) || downloads != 0 || total < 2*len(files) {
					t.Fatalf("without an archive: %d blob requests, %d downloads, %d API requests", blobs, downloads, total)
				}
			} else {
				if len(rejections) != 0 {
					t.Fatalf("archive rejected: %v", rejections)
				}
				// The search costs the commit, the tarball redirect and one
				// listing of the whole tree, whichever directories differ
				// from the tarball. Each left-out file is then read by the
				// blob ID that the tree gives for it.
				if blobs != leftOut || downloads != 1 || count("/git/trees/") != 1 || total != 3+leftOut {
					t.Fatalf("with the archive: %d blob requests, %d downloads, %d API requests: %v", blobs, downloads, total, requestPaths(server))
				}
			}

			// Both paths show a submodule the same way: an entry that is
			// neither a directory nor a regular file, which searches skip.
			want := "-rw-r--r-- README\n---------- decNumber\n---------- oniguruma\n" +
				"/hello/modules\n/hello/modules/deep\n/hello/modules/deep/libx\n" +
				"cd: open directory /hello/vendor/oniguruma: not a directory\n"
			if got := run("ls -l /hello/vendor | grep -v total; find /hello/modules; cd /hello/vendor/oniguruma 2>&1 || true"); got != want {
				t.Fatalf("submodules shown as:\n%s\nwant:\n%s", got, want)
			}
			if got := run("cd /hello && git status --short && rg -c TODO vendor"); got != "vendor/README:1\n" {
				t.Fatalf("status and search = %q", got)
			}
			if test.attributes {
				// Left-out paths are listed and read like any other.
				if got := run("ls -a /hello/build /hello/docs; cat /hello/build/.gitignore /hello/docs/manual.md"); got != "/hello/build:\n.\n..\n.gitignore\n\n/hello/docs:\n.\n..\nmanual.md\n*\nTODO document\n" {
					t.Fatalf("left-out paths = %q", got)
				}
			}
			if test.archive && (count("/git/blobs/") != leftOut || downloads != 1) {
				t.Fatalf("later reads left the archive: %v", requestPaths(server)[total:])
			}
		})
	}
}

func requestPaths(server *fakegithub.Server) []string {
	var paths []string
	for _, r := range server.Requests() {
		paths = append(paths, r.Path)
	}
	return paths
}
