package githttp

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestPublishAgainstGitHTTPBackend(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is required for the HTTP backend fixture")
	}
	repoRoot := t.TempDir()
	repo := filepath.Join(repoRoot, "fixture.git")
	env := append(os.Environ(), "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.test", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.test")
	git := func(input string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Env = env
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("", "init", "--bare", repo)
	git("", "-C", repo, "config", "http.receivepack", "true")
	blob := git("keep\n", "-C", repo, "hash-object", "-w", "--stdin")
	tree := git("100755 blob "+blob+"\tkeep.txt\n", "-C", repo, "mktree")
	parent := git("parent", "-C", repo, "commit-tree", tree)
	moved := git("concurrent", "-C", repo, "commit-tree", tree, "-p", parent)
	const ref = "refs/heads/main"
	git("", "-C", repo, "update-ref", ref, parent)

	var posts int
	var moveBeforePost bool
	var loseAcknowledgment bool
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodPost {
			posts++
			if moveBeforePost {
				git("", "-C", repo, "update-ref", ref, moved, parent)
				moveBeforePost = false
			}
		}
		cmd := exec.CommandContext(req.Context(), "git", "http-backend")
		cmd.Env = append(env, "GIT_PROJECT_ROOT="+repoRoot, "GIT_HTTP_EXPORT_ALL=1", "PATH_INFO="+req.URL.Path,
			"QUERY_STRING="+req.URL.RawQuery, "REQUEST_METHOD="+req.Method, "CONTENT_TYPE="+req.Header.Get("Content-Type"),
			fmt.Sprintf("CONTENT_LENGTH=%d", req.ContentLength))
		cmd.Stdin = req.Body
		if req.Body != nil {
			defer req.Body.Close()
		}
		out, err := cmd.Output()
		if err != nil {
			return nil, err
		}
		if req.Method == http.MethodPost && loseAcknowledgment {
			loseAcknowledgment = false
			return nil, io.ErrUnexpectedEOF
		}
		status := "200 OK"
		if first, rest, ok := bytes.Cut(out, []byte("\r\n")); ok && bytes.HasPrefix(first, []byte("Status: ")) {
			status = string(bytes.TrimPrefix(first, []byte("Status: ")))
			out = rest
		}
		return http.ReadResponse(bufio.NewReader(io.MultiReader(strings.NewReader("HTTP/1.0 "+status+"\r\n"), bytes.NewReader(out))), req)
	})}
	publisher, err := New(Config{
		CloneURL:    "http://git.example.test/fixture.git",
		Client:      client,
		AuthorName:  "Fixture",
		AuthorEmail: "fixture@example.test",
		IsAncestor: func(_ context.Context, candidate, tip string) (bool, error) {
			log := git("", "-C", repo, "rev-list", "--parents", "-n", "2", tip)
			var commits []scm.Commit
			for _, line := range strings.Split(log, "\n") {
				fields := strings.Fields(line)
				commits = append(commits, scm.Commit{ID: fields[0], Parents: fields[1:]})
			}
			return IsAncestorInLog(candidate, tip, commits), nil
		},
		ListTree: func(_ context.Context, pin, dir string) ([]TreeEntry, error) {
			if pin != parent || dir != "" {
				t.Fatalf("unexpected tree request %q at %q", dir, pin)
			}
			return []TreeEntry{{Name: "keep.txt", OID: blob, Mode: 0o755}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	changes := []scm.Change{{Path: "new/file.txt", Data: []byte("new content\n")}}
	moveBeforePost = true
	if _, err := publisher.Publish(ctx, "main", parent, changes, "update"); !errors.Is(err, scm.ErrConflict) {
		t.Fatalf("concurrent push: %v", err)
	}
	if got := git("", "-C", repo, "rev-parse", ref); got != moved {
		t.Fatalf("concurrent tip was overwritten: %s", got)
	}
	if _, err := publisher.Publish(ctx, "main", parent, changes, "update"); !errors.Is(err, scm.ErrConflict) || posts != 1 {
		t.Fatalf("stale push: %v, posts: %d", err, posts)
	}

	git("", "-C", repo, "update-ref", ref, parent, moved)
	id, err := publisher.Publish(ctx, "main", parent, changes, "update")
	if err != nil {
		t.Fatal(err)
	}
	if got := git("", "-C", repo, "rev-parse", ref); got != id {
		t.Fatalf("returned %s, installed %s", id, got)
	}
	if got := git("", "-C", repo, "rev-parse", ref+"^"); got != parent {
		t.Fatalf("unexpected commit parent %s", got)
	}
	if got := git("", "-C", repo, "show", ref+":new/file.txt"); got != "new content" {
		t.Fatalf("changed content: %q", got)
	}
	if got := git("", "-C", repo, "ls-tree", ref, "keep.txt"); !strings.HasPrefix(got, "100755 blob "+blob+"\t") {
		t.Fatalf("untouched executable: %q", got)
	}

	git("", "-C", repo, "update-ref", ref, parent, id)
	loseAcknowledgment = true
	ctx = scm.WithCommitTime(ctx, time.Date(2026, 12, 4, 1, 2, 3, 0, time.UTC))
	id, err = publisher.Publish(ctx, "main", parent, changes, "lost acknowledgment")
	if !errors.Is(err, ErrUnconfirmed) || id == "" {
		t.Fatalf("lost acknowledgment: id %q, error %v", id, err)
	}
	if got := git("", "-C", repo, "rev-parse", ref); got != id {
		t.Fatalf("candidate %s, installed %s", id, got)
	}
	beforeRetry := posts
	retried, err := publisher.Publish(ctx, "main", parent, changes, "lost acknowledgment")
	if err != nil || retried != id || posts != beforeRetry {
		t.Fatalf("acknowledgment recovery: id %q, error %v, additional posts %d", retried, err, posts-beforeRetry)
	}

	tip := git("subsequent commit", "-C", repo, "commit-tree", tree, "-p", id)
	git("", "-C", repo, "update-ref", ref, tip, id)
	retried, err = publisher.Publish(ctx, "main", parent, changes, "lost acknowledgment")
	if err != nil || retried != id || posts != beforeRetry {
		t.Fatalf("ancestor recovery: id %q, error %v, additional posts %d", retried, err, posts-beforeRetry)
	}
	if _, err := publisher.Publish(ctx, "main", parent, changes, "unrelated"); !errors.Is(err, scm.ErrConflict) || posts != beforeRetry {
		t.Fatalf("diverged replay: %v, additional posts %d", err, posts-beforeRetry)
	}
}

func TestPublishRequiresReportStatus(t *testing.T) {
	const parent = "1111111111111111111111111111111111111111"
	pkt := func(line string) string {
		return fmt.Sprintf("%04x%s", len(line)+4, line)
	}
	publisher, err := New(Config{
		CloneURL: "https://git.example.test/fixture.git",
		Client: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.Method != http.MethodGet {
				t.Fatalf("unsupported receive-pack attempted %s", req.Method)
			}
			advertisement := pkt("# service=git-receive-pack\n") + "0000" + pkt(parent+" refs/heads/main\x00 delete-refs\n") + "0000"
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/x-git-receive-pack-advertisement"}},
				Body:       io.NopCloser(strings.NewReader(advertisement)),
			}, nil
		})},
		AuthorName:  "Fixture",
		AuthorEmail: "fixture@example.test",
		ListTree: func(context.Context, string, string) ([]TreeEntry, error) {
			t.Fatal("unsupported receive-pack attempted to build a pack")
			return nil, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = publisher.Publish(context.Background(), "main", parent, nil, "update")
	if !errors.Is(err, scm.ErrUnsupported) {
		t.Fatalf("expected unsupported, got %v", err)
	}
}
