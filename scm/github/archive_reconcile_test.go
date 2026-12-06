package github_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/internal/fakegithub"
	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/scm/github"
	"github.com/Suhaibinator/AgentFS/scm/snapshot"
	"github.com/Suhaibinator/AgentFS/shell"
	"github.com/Suhaibinator/AgentFS/vfs"
)

// archiveRun is what a script printed in a workspace that mounts a
// repository built by git at /hello, and what it cost.
type archiveRun struct {
	out        string
	rejections []error
	accepted   []snapshot.Differences
	requests   []string // API request paths, with their queries
	downloads  int
	fixture    gitFixture
}

func (r archiveRun) count(infix string) (n int) {
	for _, request := range r.requests {
		if strings.Contains(request, infix) {
			n++
		}
	}
	return n
}

// runInGitRepo runs script against the repository, through the archive
// snapshot or, without archive, through API reads alone. serve may change
// what the fake GitHub answers.
func runInGitRepo(t *testing.T, files, submodules map[string]string, archive bool, script string, serve func(*fakegithub.Server, gitFixture)) archiveRun {
	t.Helper()
	server, provider := fakeForge(t)
	server.AddRepo("octo", "hello")
	run := archiveRun{fixture: serveGitRepo(t, server, files, submodules)}
	if serve != nil {
		serve(server, run.fixture)
	}
	err := provider.WithArchiveDownloads(github.ArchiveConfig{DownloadClient: &http.Client{Transport: archiveTransport(func(*http.Request) (*http.Response, error) {
		run.downloads++
		w := httptest.NewRecorder()
		w.Write(run.fixture.tarball)
		return w.Result(), nil
	})}})
	if err != nil {
		t.Fatal(err)
	}
	anyone := func(context.Context, string) error { return nil }
	var mounted scm.Provider = scm.NewCache(provider, 16<<20, anyone)
	if archive {
		mounted = snapshot.New(mounted, snapshot.Config{
			Authorize: anyone, FetchArchive: provider.FetchArchive,
			Rejected: func(_, _ string, err error) { run.rejections = append(run.rejections, err) },
			Accepted: func(_, _ string, differences snapshot.Differences) { run.accepted = append(run.accepted, differences) },
		})
	}
	state := vfs.NewState()
	state.Mounts["/hello"] = vfs.Mount{Provider: "github", Repository: "octo/hello", Commit: run.fixture.commit, Branch: "main"}
	workspace, err := vfs.Open(state, map[string]scm.Provider{"github": mounted})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := shell.New().Run(context.Background(), workspace, script, &out, &out); err != nil {
		t.Fatalf("Run(%q): %v", script, err)
	}
	run.out = out.String()
	for _, request := range server.Requests() {
		path := request.Path
		if len(request.Query) != 0 {
			path += "?" + request.Query.Encode()
		}
		run.requests = append(run.requests, path)
	}
	return run
}

// A repository with an export-ignored file in each of hundreds of
// directories costs the same three API requests to load as one without:
// the commit, the tarball redirect and one listing of the whole tree. The
// archive was verified with one request per differing directory before, and
// rejected after 256 of them.
func TestArchiveVerificationCostsOneTreeRequest(t *testing.T) {
	for _, dirs := range []int{100, 300} {
		t.Run(fmt.Sprint(dirs), func(t *testing.T) {
			files := map[string]string{".gitattributes": ".gitignore export-ignore\n", "small/a.c": "TODO\n"}
			for i := range dirs {
				files[fmt.Sprintf("pkg%03d/.gitignore", i)] = "*.o\n"
				files[fmt.Sprintf("pkg%03d/main.c", i)] = fmt.Sprintf("TODO %d\n", i)
			}
			const script = "grep -rn TODO /hello/small"
			with := runInGitRepo(t, files, nil, true, script, nil)
			if len(with.rejections) != 0 || len(with.accepted) != 1 || with.accepted[0].TreeRequests != 1 || with.accepted[0].OnDemand != dirs {
				t.Fatalf("rejections = %v, accepted = %+v", with.rejections, with.accepted)
			}
			if with.out != "/hello/small/a.c:1:TODO\n" {
				t.Fatalf("output = %q", with.out)
			}
			// The shell first looks up /hello/small, which costs the commit
			// and the root tree.
			if len(with.requests) != 5 || with.count("/git/trees/") != 2 || with.count("?recursive=1") != 1 || with.count("/git/blobs/") != 0 || with.downloads != 1 {
				t.Fatalf("%d API requests and %d downloads: %v", len(with.requests), with.downloads, with.requests)
			}
			without := runInGitRepo(t, files, nil, false, script, nil)
			if without.out != with.out || len(without.requests) <= len(with.requests) {
				t.Fatalf("without the archive: %q after %d API requests", without.out, len(without.requests))
			}
			t.Logf("%d directories: %d API requests with the archive, %d without", dirs, len(with.requests), len(without.requests))
		})
	}
}

// GitHub cuts the listing of a very large tree short. The directories that
// differ and that the listing lacks are then read one by one, up to 32.
func TestTruncatedTreeListingFallsBackToTreeReads(t *testing.T) {
	const kept = 20
	for _, test := range []struct {
		dirs      int
		treeReads int // the root and each directory that the listing lacks
		accepted  bool
	}{
		{40, 1 + 20, true},
		{51, 1 + 31, true},
		{52, 32, false},
	} {
		t.Run(fmt.Sprint(test.dirs), func(t *testing.T) {
			files := map[string]string{".gitattributes": ".gitignore export-ignore\n", "small/a.c": "TODO\n"}
			for i := range test.dirs {
				files[fmt.Sprintf("pkg%03d/.gitignore", i)] = "*.o\n"
				files[fmt.Sprintf("pkg%03d/main.c", i)] = fmt.Sprintf("TODO %d\n", i)
			}
			// The listing holds .gitattributes and the first directories.
			truncate := func(server *fakegithub.Server, fixture gitFixture) {
				body, err := json.Marshal(map[string]any{"sha": fixture.tree, "tree": fixture.listing[:1+3*kept], "truncated": true})
				if err != nil {
					t.Fatal(err)
				}
				server.SetAPIFixture("/repos/octo/hello/git/trees/"+fixture.tree+"?recursive=1", fakegithub.APIFixture{Body: string(body)})
			}
			run := runInGitRepo(t, files, nil, true, "grep -rn TODO /hello/small", truncate)
			if run.out != "/hello/small/a.c:1:TODO\n" {
				t.Fatalf("output = %q", run.out)
			}
			// The shell's lookup of /hello/small reads the root tree once
			// more, before the search.
			if run.count("?recursive=1") != 1 || run.count("/git/trees/") < 2+test.treeReads {
				t.Fatalf("%d tree requests, want one listing and %d tree reads: %v", run.count("/git/trees/"), test.treeReads, run.requests)
			}
			if test.accepted {
				if len(run.rejections) != 0 || len(run.accepted) != 1 || run.accepted[0].TreeRequests != 1+test.treeReads || run.count("/git/trees/") != 2+test.treeReads {
					t.Fatalf("rejections = %v, accepted = %+v, %d tree requests", run.rejections, run.accepted, run.count("/git/trees/"))
				}
				return
			}
			if len(run.rejections) != 1 || !strings.Contains(run.rejections[0].Error(), "more than 32 directories") || len(run.accepted) != 0 {
				t.Fatalf("rejections = %v, accepted = %+v", run.rejections, run.accepted)
			}
		})
	}
}

// git archive, and so GitHub's tarball, rewrites files that have the
// export-subst and eol attributes. The workspace serves their blobs, byte
// for byte, and the rest of the archive.
func TestRewrittenArchiveFilesAreServedFromTheirBlobs(t *testing.T) {
	for _, test := range []struct {
		name      string
		files     map[string]string
		rewritten string
		blob      string
		archived  string // what the tarball holds instead; "" when it depends on the commit
	}{
		{"export-subst", map[string]string{
			".gitattributes": "version.txt export-subst\n",
			"version.txt":    "TODO $Format:%H$\n",
			"src/a.c":        "TODO a\n",
		}, "version.txt", "TODO $Format:%H$\n", ""},
		{"eol=crlf", map[string]string{
			".gitattributes": "*.bat text eol=crlf\n",
			"gradlew.bat":    "@echo TODO\necho done\n",
			"src/a.c":        "TODO a\n",
		}, "gradlew.bat", "@echo TODO\necho done\n", "@echo TODO\r\necho done\r\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			script := "grep -rn TODO /hello | sort; cat /hello/" + test.rewritten + "; cd /hello && git status --short"
			with := runInGitRepo(t, test.files, nil, true, script, nil)
			archived := test.archived
			if archived == "" {
				archived = "TODO " + with.fixture.commit + "\n"
			}
			if entry := tarEntry(t, with.fixture.tarball, test.rewritten); entry != archived {
				t.Fatalf("the tarball holds %q, want the rewritten %q", entry, archived)
			}
			if len(with.rejections) != 0 || len(with.accepted) != 1 || fmt.Sprint(with.accepted[0].Rewritten) != "["+test.rewritten+"]" {
				t.Fatalf("rejections = %v, accepted = %+v", with.rejections, with.accepted)
			}
			if !strings.HasSuffix(with.out, test.blob) || strings.Contains(with.out, "\r") || strings.Contains(with.out, with.fixture.commit) {
				t.Fatalf("output = %q, want the blob %q", with.out, test.blob)
			}
			// The commit, the tarball redirect, the tree and the one blob.
			if len(with.requests) != 4 || with.count("/git/blobs/") != 1 || with.downloads != 1 {
				t.Fatalf("%d API requests and %d downloads: %v", len(with.requests), with.downloads, with.requests)
			}
			without := runInGitRepo(t, test.files, nil, false, script, nil)
			if with.out != without.out {
				t.Fatalf("with the archive:\n%s\nwithout:\n%s", with.out, without.out)
			}
		})
	}
}

// A workspace looks and behaves the same whether its reads come from the
// archive or from the API: submodules, paths the archive left out, and
// writes over both.
func TestArchiveAndAPIReadsShowTheSameWorkspace(t *testing.T) {
	files := map[string]string{
		"README": "x\n", "vendor/README": "y\n", "docs/guide.md": "x guide\n", "tool.sh": "#!/bin/sh\necho x\n",
		".gitattributes": ".gitattributes export-ignore\n/docs export-ignore\ntool.sh export-subst\n",
	}
	submodules := map[string]string{"vendor/lib": strings.Repeat("1", 40), "src-old": strings.Repeat("2", 40)}
	for name, script := range map[string]string{
		"reads": "grep -r x /hello | sort; cat /hello/vendor/lib; echo rc=$?; ls -la /hello /hello/vendor /hello/docs; echo rc=$?; wc -c /hello/vendor/lib; echo rc=$?; " +
			"test -e /hello/vendor/lib && echo exists; test -d /hello/vendor/lib && echo dir; test -f /hello/vendor/lib && echo file; " +
			"find /hello | sort; cd /hello && git status --short; git diff; git ls-files | sort; rg -l . vendor docs | sort; echo rc=$?",
		"writes": "grep -r x /hello >/dev/null; echo hi > /hello/vendor/lib/f; echo rc=$?; mkdir /hello/vendor/lib/d; echo rc=$?; rm /hello/vendor/lib; echo rc=$?; " +
			"echo z > /hello/.gitattributes; echo more >> /hello/docs/guide.md; rm /hello/tool.sh; cd /hello && git status --short; git diff",
	} {
		t.Run(name, func(t *testing.T) {
			with := runInGitRepo(t, files, submodules, true, script, nil)
			if len(with.rejections) != 0 || len(with.accepted) != 1 {
				t.Fatalf("rejections = %v, accepted = %+v", with.rejections, with.accepted)
			}
			without := runInGitRepo(t, files, submodules, false, script, nil)
			if with.out != without.out {
				t.Fatalf("with the archive:\n%s\nwithout:\n%s", with.out, without.out)
			}
			if !strings.Contains(with.out, "guide") || len(with.requests) >= len(without.requests) {
				t.Fatalf("output = %q after %d API requests, against %d without the archive", with.out, len(with.requests), len(without.requests))
			}
		})
	}
}

// tarEntry returns the content of the file name in a tarball with one
// top-level directory.
func tarEntry(t *testing.T, tarball []byte, name string) string {
	t.Helper()
	unzipped, err := gzip.NewReader(bytes.NewReader(tarball))
	if err != nil {
		t.Fatal(err)
	}
	reader := tar.NewReader(unzipped)
	for {
		header, err := reader.Next()
		if err != nil {
			t.Fatalf("no %s in the tarball: %v", name, err)
		}
		if _, rest, _ := strings.Cut(header.Name, "/"); rest == name {
			data, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
			return string(data)
		}
	}
}
