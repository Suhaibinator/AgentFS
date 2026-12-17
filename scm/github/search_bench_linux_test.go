package github

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/snapshot"
	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/vfs"
)

// Keep this harness runnable on the pre-disk-cache revision as well.
// See scripts/benchmark-search.sh. There is no network or simulated latency.
func TestSearchBaseline(t *testing.T) {
	runSearchBenchmark(t, nil)
}

type diskSetup func(t *testing.T, dir, domain string, config *snapshot.Config) func()

const (
	searchFiles = 2048
	fileBytes   = 4096
	needle      = "rare_search_marker"
)

type searchFixture struct {
	root, commit, want string
	github             *Provider
	requests, checks   atomic.Int64
}

func makeSearchFixture(t *testing.T) *searchFixture {
	f := &searchFixture{root: t.TempDir()}
	git := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = f.root
		cmd.Env = []string{"GIT_CONFIG_NOSYSTEM=1", "HOME=" + f.root, "LC_ALL=C",
			"GIT_AUTHOR_DATE=2001-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2001-01-01T00:00:00Z"}
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(args, err)
		}
		return string(out)
	}
	git("init", "-q", "--object-format=sha1")
	var want strings.Builder
	for i := range searchFiles {
		name := fmt.Sprintf("pkg%02d/file%04d.go", i/32, i)
		if i%32 == 0 {
			if err := os.Mkdir(filepath.Join(f.root, filepath.Dir(name)), 0755); err != nil {
				t.Fatal(err)
			}
		}
		source := fmt.Sprintf("package sample\n// file %d\n", i)
		if i%100 == 0 {
			source += "// " + needle + "\n"
			fmt.Fprintf(&want, "./%s\n", name)
		}
		line := fmt.Sprintf("// sample code line in file %d\n", i)
		source += strings.Repeat(line, fileBytes/len(line)+1)
		if err := os.WriteFile(filepath.Join(f.root, name), []byte(source[:fileBytes]), 0644); err != nil {
			t.Fatal(err)
		}
	}
	f.want = want.String()
	git("add", "--all")
	git("-c", "user.name=Bench", "-c", "user.email=bench@example.test", "commit", "-qm", "fixture")
	f.commit = strings.TrimSpace(git("rev-parse", "HEAD"))
	tree := strings.TrimSpace(git("rev-parse", "HEAD^{tree}"))
	archive := git("archive", "--format=tar.gz", "--prefix=work/", "HEAD")
	t.Logf("%d files, %d bytes, %d bytes compressed, %d matching paths", searchFiles, searchFiles*fileBytes, len(archive), strings.Count(f.want, "\n"))
	f.github = fakeProvider(t, func(w http.ResponseWriter, r *http.Request) {
		f.requests.Add(1)
		switch r.URL.Path {
		case "/api/v3/repos/owner/repo/git/commits/" + f.commit:
			fmt.Fprintf(w, `{"sha":%q,"tree":{"sha":%q}}`, f.commit, tree)
		case "/api/v3/repos/owner/repo/tarball/" + f.commit:
			w.Header().Set("Location", "https://example.test/archive")
			w.WriteHeader(http.StatusFound)
		default:
			t.Errorf("unexpected API request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	if err := f.github.WithArchiveDownloads(ArchiveConfig{
		DownloadClient: &http.Client{Transport: localTransport(func(req *http.Request) (*http.Response, error) {
			f.requests.Add(1)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(archive)), Request: req}, nil
		})},
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *searchFixture) native() *exec.Cmd {
	cmd := exec.Command("rg", "-lF", needle, ".")
	cmd.Dir = f.root
	cmd.Env = []string{"LC_ALL=C", "TZ=UTC", "TERM=dumb", "HOME=" + f.root}
	return cmd
}

// Maxrss from Wait includes the Go parent at fork on Linux. Sample the
// kernel's high-water mark after exec, outside of all timed measurements.
func (f *searchFixture) nativePeakKiB(t *testing.T) int64 {
	var peak int64
	for range 5 {
		cmd := f.native()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		name := fmt.Sprintf("/proc/%d/status", cmd.Process.Pid)
		for {
			data, err := os.ReadFile(name)
			if err != nil || bytes.Contains(data, []byte("State:\tZ")) {
				break
			}
			if bytes.HasPrefix(data, []byte("Name:\trg\n")) {
				_, rest, ok := strings.Cut(string(data), "VmHWM:")
				if ok {
					n, err := strconv.ParseInt(strings.Fields(rest)[0], 10, 64)
					if err != nil {
						t.Error(err)
					}
					peak = max(peak, n)
				}
			}
		}
		if err := cmd.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	return peak
}

func (f *searchFixture) query(t *testing.T, provider scm.Provider) time.Duration {
	var out, diag bytes.Buffer
	start := time.Now()
	if provider == nil {
		cmd := f.native()
		cmd.Stdout, cmd.Stderr = &out, &diag
		if err := cmd.Run(); err != nil {
			t.Errorf("rg: %v, %s", err, &diag)
			return 0
		}
	} else {
		state := vfs.NewState()
		state.Cwd = "/work"
		state.Mounts["/work"] = vfs.Mount{Provider: "gh", Repository: "owner/repo", Commit: f.commit}
		ws, err := vfs.Open(state, map[string]scm.Provider{"gh": provider})
		if err != nil {
			t.Error(err)
			return 0
		}
		if status, err := shell.New().Run(t.Context(), ws, "rg -lF "+needle+" .", &out, &diag); status != 0 || err != nil {
			t.Errorf("search: %d %v, %s", status, err, &diag)
			return 0
		}
	}
	elapsed := time.Since(start)
	lines := strings.SplitAfter(out.String(), "\n")
	slices.Sort(lines)
	if got := strings.Join(lines, ""); got != f.want || diag.Len() != 0 {
		t.Errorf("inconsistent search: %q, %q", got, &diag)
	}
	return elapsed
}

func runSearchBenchmark(t *testing.T, disk diskSetup) {
	if os.Getenv("AGENTFS_BENCH_RUNS") == "" {
		t.Skip("run scripts/benchmark-search.sh to enable")
	}
	runs, err := strconv.Atoi(os.Getenv("AGENTFS_BENCH_RUNS"))
	if err != nil || runs < 1 {
		t.Fatal("invalid AGENTFS_BENCH_RUNS")
	}
	f := makeSearchFixture(t)
	if disk == nil {
		t.Logf("native observed peak RSS: %d KiB", f.nativePeakKiB(t))
	}
	for _, sessions := range []int{1, 4} {
		modes := []string{"cold", "resident", "native"}
		if disk != nil {
			modes = []string{"cold", "resident", "reopen"}
		}
		for _, mode := range modes {
			t.Run(fmt.Sprintf("%s/%d", mode, sessions), func(t *testing.T) {
				dir := t.TempDir()
				var durations []time.Duration
				var allocated int64
				var providers []scm.Provider
				var before, after runtime.MemStats
				runtime.GC()
				runtime.ReadMemStats(&before)
				var closeCache func()
				for wave := -1; wave < runs; wave++ {
					if mode != "resident" || providers == nil {
						config := snapshot.Config{
							FetchArchive: f.github.FetchArchive,
							Authorize: func(context.Context, string) error {
								f.checks.Add(1)
								return nil
							},
							Rejected: func(_, _ string, err error) { t.Error(err) },
						}
						if disk != nil {
							domain := "team"
							if mode == "cold" {
								domain += strconv.Itoa(wave)
							}
							closeCache = disk(t, dir, domain, &config)
						}
						providers = make([]scm.Provider, sessions)
						if mode != "native" {
							for i := range providers {
								providers[i] = snapshot.New(f.github, config)
							}
						}
					}
					if wave == 0 {
						f.requests.Store(0)
						f.checks.Store(0)
					}
					d := make([]time.Duration, sessions)
					var start, end runtime.MemStats
					runtime.ReadMemStats(&start)
					var wg sync.WaitGroup
					for i, p := range providers {
						wg.Go(func() { d[i] = f.query(t, p) })
					}
					wg.Wait()
					runtime.ReadMemStats(&end)
					if closeCache != nil && (mode != "resident" || wave == runs-1) {
						closeCache()
					}
					if t.Failed() {
						t.FailNow()
					}
					if wave >= 0 {
						durations = append(durations, d...)
						allocated += int64(end.TotalAlloc - start.TotalAlloc)
					}
				}
				runtime.GC()
				runtime.ReadMemStats(&after)
				runtime.KeepAlive(providers)
				retained := int64(after.HeapAlloc) - int64(before.HeapAlloc)
				var stored int64
				if err := filepath.WalkDir(dir, func(_ string, e os.DirEntry, err error) error {
					if err == nil && !e.IsDir() {
						info, err := e.Info()
						if err != nil {
							return err
						}
						stored += info.Size()
					}
					return err
				}); err != nil {
					t.Fatal(err)
				}
				slices.Sort(durations)
				n := int64(len(durations))
				wantRequests := int64(0)
				if mode == "cold" {
					wantRequests = 3 * n
					if disk != nil {
						wantRequests = 3 * int64(runs)
					}
				}
				if f.requests.Load() != wantRequests || (mode != "native" && f.checks.Load() < n) {
					t.Errorf("requests=%d (want %d), checks=%d", f.requests.Load(), wantRequests, f.checks.Load())
				}
				t.Logf("n=%d p50=%s p95=%s requests=%d grants/query=%.2f allocated/query=%d retained=%d disk=%d",
					n, durations[(50*n-1)/100], durations[(95*n-1)/100], f.requests.Load(), float64(f.checks.Load())/float64(n), allocated/n, retained, stored)
			})
		}
	}
}
