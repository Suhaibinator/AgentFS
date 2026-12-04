package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/snapshot"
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
			var metadata, downloads, blobs int
			p := fakeProvider(t, func(w http.ResponseWriter, r *http.Request) {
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
			wrapped := snapshot.New(p, snapshot.Config{
				Authorize:    func(context.Context, string) error { return nil },
				FetchArchive: p.FetchArchive,
			})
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
