package github

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/snapshot"
	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/vfs"
)

func TestGitHubArchiveSnapshot(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git unavailable")
	}
	dir := t.TempDir()
	run := func(args ...string) []byte {
		t.Helper()
		cmd := exec.Command(git, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
		body, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return body
	}
	run("init", "--object-format=sha1")
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("archive data\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "file")
	run("-c", "user.name=Test", "-c", "user.email=test@example.test", "commit", "-m", "snapshot")
	commit := strings.TrimSpace(string(run("rev-parse", "HEAD")))
	tree := strings.TrimSpace(string(run("rev-parse", "HEAD^{tree}")))
	tarball := run("archive", "--format=tar.gz", "--prefix=owner-repo-"+commit[:7]+"/", "HEAD")

	for _, correctTree := range []bool{true, false} {
		t.Run(fmt.Sprintf("verified=%v", correctTree), func(t *testing.T) {
			rootID := tree
			if !correctTree {
				rootID = strings.Repeat("1", 40)
			}
			var metadata, downloads, blobs, requests, checks int
			p := fakeProvider(t, func(w http.ResponseWriter, r *http.Request) {
				requests++
				switch r.URL.Path {
				case "/api/v3/repos/owner/repo/git/commits/" + commit:
					metadata++
					fmt.Fprintf(w, `{"sha":%q,"tree":{"sha":%q}}`, commit, rootID)
				case "/api/v3/repos/owner/repo/tarball/" + commit:
					w.Header().Set("Location", "https://archives.example.test/archive?download=secret")
					w.WriteHeader(http.StatusFound)
				case "/api/v3/repos/owner/repo/git/trees/" + rootID:
					fmt.Fprint(w, `{"tree":[{"path":"file","mode":"100644","type":"blob","sha":"blob"}]}`)
				case "/api/v3/repos/owner/repo/git/blobs/blob":
					blobs++
					fmt.Fprint(w, `{"content":"bGF6eSBkYXRhCg==","encoding":"base64"}`)
				default:
					t.Errorf("unexpected API path %s", r.URL.Path)
					http.NotFound(w, r)
				}
			})
			ctx := context.Background()
			if _, err := p.FetchArchive(ctx, "owner/repo", commit); !errors.Is(err, scm.ErrUnsupported) {
				t.Fatalf("archive disabled error = %v", err)
			}
			err := p.WithArchiveDownloads(ArchiveConfig{
				RedirectOrigin: "https://archives.example.test",
				DownloadClient: &http.Client{Transport: localTransport(func(req *http.Request) (*http.Response, error) {
					downloads++
					if req.URL.Host != "archives.example.test" || req.URL.Path != "/archive" || req.URL.RawQuery != "download=secret" ||
						req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" || req.Header.Get("Referer") != "" {
						t.Error("invalid archive download endpoint or leaked API credentials")
					}
					w := httptest.NewRecorder()
					w.Write(tarball)
					return w.Result(), nil
				})},
			})
			if err != nil {
				t.Fatal(err)
			}
			disk, err := snapshot.NewDiskCache(t.TempDir(), 1<<20)
			if err != nil {
				t.Fatal(err)
			}
			defer disk.Close()
			scope, err := disk.Scope("team", "example.test")
			if err != nil {
				t.Fatal(err)
			}
			config := snapshot.Config{
				Disk:         scope,
				Authorize:    func(context.Context, string) error { checks++; return nil },
				FetchArchive: p.FetchArchive,
			}
			wrapped := snapshot.New(p, config)
			if err := wrapped.(interface {
				PrepareSearch(context.Context, string, string) error
			}).PrepareSearch(ctx, "owner/repo", commit); err != nil {
				t.Fatal(err)
			}
			want, wantMetadata, wantBlobs := "archive data\n", 1, 0
			if !correctTree {
				want, wantMetadata, wantBlobs = "lazy data\n", 2, 1
			}
			data, err := wrapped.ReadFile(ctx, "owner/repo", commit, "file")
			if err != nil || string(data) != want || metadata != wantMetadata || downloads != 1 || blobs != wantBlobs {
				t.Fatalf("ReadFile = %q, %v; commit/download/blob requests = %d/%d/%d", data, err, metadata, downloads, blobs)
			}
			if correctTree {
				// The only shared state is the disk cache. Even a new wrapper
				// must make no GitHub request for the entire walk.
				state := vfs.NewState()
				state.Mounts["/src"] = vfs.Mount{Provider: "gh", Repository: "owner/repo", Commit: commit}
				for _, script := range []string{"rg -n archive /src", "grep -rn archive /src", "rg -q archive /src"} {
					before, grants := requests, checks
					ws, err := vfs.Open(state, map[string]scm.Provider{"gh": snapshot.New(p, config)})
					if err != nil {
						t.Fatal(err)
					}
					var out, diag bytes.Buffer
					status, err := shell.New().Run(ctx, ws, script, &out, &diag)
					want := "/src/file:1:archive data\n"
					if strings.Contains(script, "-q") {
						want = ""
					}
					if status != 0 || err != nil || out.String() != want || diag.Len() != 0 || requests != before || downloads != 1 || checks <= grants {
						t.Errorf("%s: %d %v, output %q, stderr %q, %d requests, %d downloads, %d grant checks", script, status, err, out.String(), diag.String(), requests-before, downloads, checks-grants)
					}
				}
			}
		})
	}
}

func TestGitHubArchiveRedirects(t *testing.T) {
	commit := strings.Repeat("1", 40)
	for _, tc := range []struct {
		name, location string
		status         int
		wantDownload   bool
	}{
		{"public codeload", "https://codeload.github.com/owner/repo/legacy.tar.gz/" + commit, http.StatusOK, true},
		{"same origin", "/archives/" + commit, http.StatusOK, true},
		{"download redirect", "https://codeload.github.com/archives/" + commit, http.StatusFound, true},
		{"third party", "https://untrusted.test/archive", 0, false},
		{"non HTTPS", "http://codeload.github.com/archive", 0, false},
		{"other port", "https://codeload.github.com:444/archive", 0, false},
		{"userinfo", "https://user:secret@codeload.github.com/archive", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var downloadAttempts int
			p, err := New("", "test-token", &http.Client{Transport: localTransport(func(req *http.Request) (*http.Response, error) {
				if req.URL.Host != "api.github.com" || req.Header.Get("Authorization") != "Bearer test-token" {
					t.Error("API transport contacted an unexpected origin or lost credentials")
				}
				w := httptest.NewRecorder()
				switch req.URL.Path {
				case "/repos/owner/repo/git/commits/" + commit:
					fmt.Fprintf(w, `{"sha":%q,"tree":{"sha":%q}}`, commit, commit)
				case "/repos/owner/repo/tarball/" + commit:
					w.Header().Set("Location", tc.location)
					w.WriteHeader(http.StatusFound)
				default:
					t.Errorf("unexpected API path %s", req.URL.Path)
				}
				return w.Result(), nil
			})})
			if err != nil {
				t.Fatal(err)
			}
			err = p.WithArchiveDownloads(ArchiveConfig{DownloadClient: &http.Client{Transport: localTransport(func(req *http.Request) (*http.Response, error) {
				downloadAttempts++
				if req.Header.Get("Authorization") != "" {
					t.Error("API credentials leaked to the archive download")
				}
				w := httptest.NewRecorder()
				w.Header().Set("Location", "https://untrusted.test/archive")
				w.WriteHeader(tc.status)
				w.WriteString("archive stream")
				return w.Result(), nil
			})}})
			if err != nil {
				t.Fatal(err)
			}
			archive, err := p.FetchArchive(context.Background(), "owner/repo", commit)
			if (downloadAttempts == 1) != tc.wantDownload || downloadAttempts > 1 || (err == nil) != (tc.status == http.StatusOK) {
				t.Fatalf("FetchArchive error = %v; downloads = %d", err, downloadAttempts)
			}
			if archive.Body != nil {
				defer archive.Body.Close()
				data, err := io.ReadAll(archive.Body)
				if err != nil || string(data) != "archive stream" || archive.TreeID != commit || !archive.StripTopLevel {
					t.Fatalf("FetchArchive returned unexpected metadata or content: %q, %v", data, err)
				}
			}
		})
	}
}

// A tree entry of every mode lists and reads the same from the archive
// snapshot as from the adapter alone. That includes mode 100664, which old
// repositories hold and which the adapter lists as neither a directory nor
// a regular file, as it lists a submodule.
func TestArchiveSnapshotListsModesAsTheAdapterDoes(t *testing.T) {
	objectID := func(kind string, data []byte) string {
		sum := sha1.Sum(append(fmt.Appendf(nil, "%s %d\x00", kind, len(data)), data...))
		return hex.EncodeToString(sum[:])
	}
	// treeObject takes entries in Git's order.
	treeObject := func(entries []treeEntry) string {
		var data []byte
		for _, entry := range entries {
			id, _ := hex.DecodeString(entry.SHA)
			data = append(fmt.Appendf(data, "%s %s\x00", strings.TrimPrefix(entry.Mode, "0"), entry.Path), id...)
		}
		return objectID("tree", data)
	}
	blob := objectID("blob", []byte("content\n"))
	target := objectID("blob", []byte("file"))
	trees := map[string][]treeEntry{}
	dir := []treeEntry{{Path: "f", Mode: "100644", Type: "blob", SHA: blob}}
	trees[treeObject(dir)] = dir
	root := []treeEntry{
		{Path: "dir", Mode: "040000", Type: "tree", SHA: treeObject(dir)},
		{Path: "exec", Mode: "100755", Type: "blob", SHA: blob},
		{Path: "file", Mode: "100644", Type: "blob", SHA: blob},
		{Path: "legacy", Mode: "100664", Type: "blob", SHA: blob},
		{Path: "link", Mode: "120000", Type: "blob", SHA: target},
		{Path: "mod", Mode: "160000", Type: "commit", SHA: strings.Repeat("7", 40)},
	}
	rootID := treeObject(root)
	trees[rootID] = root

	var tarball bytes.Buffer
	zipped := gzip.NewWriter(&tarball)
	archive := tar.NewWriter(zipped)
	for _, entry := range []tar.Header{
		{Name: "owner-repo-1234567/dir/f", Typeflag: tar.TypeReg, Mode: 0o664},
		{Name: "owner-repo-1234567/exec", Typeflag: tar.TypeReg, Mode: 0o775},
		{Name: "owner-repo-1234567/file", Typeflag: tar.TypeReg, Mode: 0o664},
		{Name: "owner-repo-1234567/legacy", Typeflag: tar.TypeReg, Mode: 0o664},
		{Name: "owner-repo-1234567/link", Typeflag: tar.TypeSymlink, Mode: 0o777, Linkname: "file"},
		{Name: "owner-repo-1234567/mod/", Typeflag: tar.TypeDir, Mode: 0o775},
	} {
		if entry.Typeflag == tar.TypeReg {
			entry.Size = int64(len("content\n"))
		}
		if err := archive.WriteHeader(&entry); err != nil {
			t.Fatal(err)
		}
		if entry.Typeflag == tar.TypeReg {
			io.WriteString(archive, "content\n")
		}
	}
	if err := errors.Join(archive.Close(), zipped.Close()); err != nil {
		t.Fatal(err)
	}

	commit := strings.Repeat("1", 40)
	p := fakeProvider(t, func(w http.ResponseWriter, r *http.Request) {
		const api = "/api/v3/repos/owner/repo/"
		kind, id, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, api+"git/"), "/")
		switch {
		case r.URL.Path == api+"git/commits/"+commit:
			fmt.Fprintf(w, `{"sha":%q,"tree":{"sha":%q}}`, commit, rootID)
		case r.URL.Path == api+"tarball/"+commit:
			w.Header().Set("Location", "/archive")
			w.WriteHeader(http.StatusFound)
		case kind == "trees" && trees[id] != nil && r.URL.Query().Get("recursive") == "":
			json.NewEncoder(w).Encode(map[string]any{"sha": id, "tree": trees[id]})
		case kind == "trees" && id == rootID:
			// The whole tree by path: the root's entries and dir/f.
			listing := append(slices.Clone(root), treeEntry{Path: "dir/f", Mode: "100644", Type: "blob", SHA: blob})
			json.NewEncoder(w).Encode(map[string]any{"sha": id, "tree": listing})
		case kind == "blobs" && id == blob:
			fmt.Fprint(w, `{"content":"Y29udGVudAo=","encoding":"base64"}`)
		case kind == "blobs" && id == target:
			fmt.Fprint(w, `{"content":"ZmlsZQ==","encoding":"base64"}`)
		default:
			t.Errorf("unexpected API path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	err := p.WithArchiveDownloads(ArchiveConfig{DownloadClient: &http.Client{Transport: localTransport(func(*http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		w.Write(tarball.Bytes())
		return w.Result(), nil
	})}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var differences []snapshot.Differences
	wrapped := snapshot.New(p, snapshot.Config{
		Authorize:    func(context.Context, string) error { return nil },
		FetchArchive: p.FetchArchive,
		Rejected:     func(_, _ string, err error) { t.Errorf("archive rejected: %v", err) },
		Accepted:     func(_, _ string, d snapshot.Differences) { differences = append(differences, d) },
	})
	if err := wrapped.(scm.SearchPreparer).PrepareSearch(ctx, "owner/repo", commit); err != nil {
		t.Fatal(err)
	}
	// The archive serves every file: nothing is read on demand.
	if len(differences) != 1 || differences[0].OnDemand != 0 {
		t.Fatalf("differences = %+v", differences)
	}
	for _, dir := range []string{"", "dir"} {
		direct, err := p.ReadDir(ctx, "owner/repo", commit, dir)
		if err != nil {
			t.Fatal(err)
		}
		archived, err := wrapped.ReadDir(ctx, "owner/repo", commit, dir)
		if err != nil || !slices.Equal(archived, direct) {
			t.Fatalf("ReadDir(%q) from the archive = %v, %v, from the adapter %v", dir, archived, err, direct)
		}
		if i := slices.IndexFunc(direct, func(e scm.Entry) bool { return e.Name == "legacy" }); dir == "" && direct[i].Mode != fs.ModeIrregular {
			t.Fatalf("mode 100664 lists as %v", direct[i].Mode)
		}
	}
	for _, name := range []string{"dir/f", "exec", "file", "legacy", "link"} {
		direct, err := p.ReadFile(ctx, "owner/repo", commit, name)
		if err != nil {
			t.Fatal(err)
		}
		archived, err := wrapped.ReadFile(ctx, "owner/repo", commit, name)
		if err != nil || !bytes.Equal(archived, direct) {
			t.Fatalf("ReadFile(%s) from the archive = %q, %v, from the adapter %q", name, archived, err, direct)
		}
	}
}
