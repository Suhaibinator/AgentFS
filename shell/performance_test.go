package shell

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/github"
	"github.com/Suhaibinator/AgentFS/vfs"
)

func benchmarkMount(b *testing.B, provider scm.Provider, commit string) *vfs.FS {
	b.Helper()
	state := vfs.NewState()
	state.Cwd = "/project"
	state.Mounts[state.Cwd] = vfs.Mount{Provider: "test", Repository: "org/project", Commit: commit}
	cache := scm.NewCache(provider, 64<<20, func(context.Context, string) error { return nil })
	workspace, err := vfs.Open(state, map[string]scm.Provider{"test": cache})
	if err != nil {
		b.Fatal(err)
	}
	return workspace
}

// Measure cold requests through the GitHub adapter for one changed file
// among 100. The transport counts requests without contacting a server.
func BenchmarkGitShowCold(b *testing.B) {
	var entries []string
	for i := range 100 {
		entries = append(entries, fmt.Sprintf(`{"path":"file%d","mode":"100644","type":"blob","sha":"original"}`, i))
	}
	base := `{"tree":[` + strings.Join(entries, ",") + `]}`
	responses := map[string]string{
		"commits":            `[{"sha":"tip","parents":[{"sha":"base"}],"commit":{"message":"edit"}}]`,
		"git/commits/base":   `{"tree":{"sha":"before"}}`,
		"git/commits/tip":    `{"tree":{"sha":"after"}}`,
		"git/trees/before":   base,
		"git/trees/after":    strings.Replace(base, `"original"`, `"changed"`, 1),
		"git/blobs/original": `{"content":"eAo=","encoding":"base64"}`,
		"git/blobs/changed":  `{"content":"eQo=","encoding":"base64"}`,
	}
	requests := 0
	transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		body, ok := responses[strings.TrimPrefix(req.URL.Path, "/repos/org/project/")]
		if !ok {
			return nil, fmt.Errorf("unexpected path %q", req.URL.Path)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})
	provider, err := github.New("https://example.invalid", "", &http.Client{Transport: transport})
	if err != nil {
		b.Fatal(err)
	}
	engine := New()
	var out bytes.Buffer
	for b.Loop() {
		out.Reset()
		workspace := benchmarkMount(b, provider, "tip")
		status, err := engine.Run(b.Context(), workspace, "git show HEAD", &out, &out)
		if err != nil || status != 0 || !strings.Contains(out.String(), "-x\n+y\n") {
			b.Fatalf("git show: %d, %v, %s", status, err, &out)
		}
	}
	b.ReportMetric(float64(requests)/float64(b.N), "requests/op")
}

func BenchmarkCachedSearch(b *testing.B) {
	for _, tc := range []struct {
		name         string
		files, lines int
		command      string
	}{
		{"wide", 2000, 1, "rg -F needle ."},
		{"literal", 1, 100000, "rg -F needle ."},
		{"regexp", 1, 100000, "rg 'need(le|les)' ."},
	} {
		b.Run(tc.name, func(b *testing.B) {
			data := bytes.Repeat([]byte("func example() { return }\n"), tc.lines)
			files := make(map[string][]byte, tc.files)
			for i := range tc.files {
				files[fmt.Sprintf("source%05d.go", i)] = data
			}
			provider := scm.NewMemory()
			id, err := provider.Seed("org/project", "main", files)
			if err != nil {
				b.Fatal(err)
			}
			workspace := benchmarkMount(b, provider, id)
			engine := New()
			run := func() {
				status, err := engine.Run(b.Context(), workspace, tc.command, io.Discard, io.Discard)
				if err != nil || status != 1 {
					b.Fatalf("search: %d, %v", status, err)
				}
			}
			run() // Fill the object cache before timing the search.
			b.SetBytes(int64(tc.files * len(data)))
			for b.Loop() {
				run()
			}
		})
	}
}

func BenchmarkGitPrintCommit(b *testing.B) {
	id := strings.Repeat("a", 40)
	parents := []string{strings.Repeat("b", 40), strings.Repeat("c", 40)}
	message := "Merge the updates\n\nFix an issue found in the latest version.\n"
	author := scm.Signature{Name: "A Developer", Email: "example@example.com", When: time.Unix(1700000000, 0).UTC()}
	repo := gitRepo{call: &Call{Stdout: &checkedWriter{writer: io.Discard}}}
	for b.Loop() {
		if err := repo.printCommit(id, message, parents, author, false); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGitCombinedPatch(b *testing.B) {
	file := func(value string) gitFile {
		data := strings.Repeat("before\n", 5000) + value + "\n" + strings.Repeat("after\n", 4999)
		return gitFile{found: true, mode: 0o644, data: []byte(data)}
	}
	change := gitCombinedPath{
		path: "example", result: file("merged"),
		parents: []gitFile{file("one"), file("two")}, added: []bool{false, false},
	}
	for b.Loop() {
		if err := gitCombinedPatch(b.Context(), io.Discard, change); err != nil {
			b.Fatal(err)
		}
	}
}
