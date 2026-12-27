package shell

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
	"github.com/Suhaibinator/AgentFS/vfs"
)

type findCountingProvider struct {
	scm.Provider
	reads, lookups int
	readErr        error
	failOnce       bool
}

func (p *findCountingProvider) ReadFile(ctx context.Context, repo, commit, name string) ([]byte, error) {
	p.reads++
	if p.readErr != nil && (!p.failOnce || p.reads == 1) {
		return nil, &fs.PathError{Op: "read", Path: name, Err: p.readErr}
	}
	return p.Provider.ReadFile(ctx, repo, commit, name)
}

func (p *findCountingProvider) LookupEntry(ctx context.Context, repo, commit, dir, name string) (scm.Entry, bool, error) {
	p.lookups++
	return scm.LookupEntry(ctx, p.Provider, repo, commit, dir, name)
}

func findStatFixture(t testing.TB, files map[string][]byte) (*vfs.FS, *findCountingProvider) {
	t.Helper()
	memory := scm.NewMemory()
	id, err := memory.Seed("project", "main", files)
	if err != nil {
		t.Fatal(err)
	}
	// Count calls above the cache so repeated reads are visible even on hits.
	cache := scm.NewCache(memory, 64<<20, func(context.Context, string) error { return nil })
	provider := &findCountingProvider{Provider: cache}
	state := vfs.NewState()
	state.Mounts["/project"] = vfs.Mount{Provider: "memory", Repository: "project", Commit: id}
	ws, err := vfs.Open(state, map[string]scm.Provider{"memory": provider})
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.Touch(t.Context(), "/ref", true); err != nil {
		t.Fatal(err)
	}
	return ws, provider
}

func TestFindShortCircuitStat(t *testing.T) {
	ws, provider := findStatFixture(t, map[string][]byte{"a": []byte("abc"), "b": []byte("def")})
	check := func(expr, want string, reads, lookups int) {
		t.Helper()
		provider.reads, provider.lookups = 0, 0
		status, out, diag := runScript(t, ws, "find /project -type f "+expr)
		if status != 0 || out != want || diag != "" {
			t.Fatalf("%s: status %d, stdout %q, stderr %q", expr, status, out, diag)
		}
		if provider.reads != reads || provider.lookups != lookups {
			t.Errorf("%s: got %d reads, %d lookups, want %d reads, %d lookups", expr, provider.reads, provider.lookups, reads, lookups)
		}
	}
	// Each ModTime and ReadBlob does one lookup for these top-level files.
	check("-newer /ref -size +0c", "", 0, 2)
	check("-newer /ref -empty", "", 0, 2)
	check("-size 0c -newer /ref", "", 2, 2)

	if err := ws.Touch(t.Context(), "/project/a", false); err != nil {
		t.Fatal(err)
	}
	check("-newer /ref -newer /ref -size +0c -size 3c ! -empty", "/project/a\n", 1, 3)
}

func TestFindStatAcrossActions(t *testing.T) {
	for _, script := range []string{
		"touch ref dir/a.txt; find dir -type f -newer ref -delete -size 6c -print",
		"touch ref; find dir -type f -size 6c -exec touch '{}' ';' ! -newer ref -print",
	} {
		status, out, diag := runScript(t, syntaxWorkspace(t), script)
		if status != 0 || out != "dir/a.txt\n" || diag != "" {
			t.Errorf("%s: status %d, stdout %q, stderr %q", script, status, out, diag)
		}
	}
}

func TestFindDeferredSizeError(t *testing.T) {
	ws, provider := findStatFixture(t, map[string][]byte{"a": []byte("abc")})
	provider.readErr = fs.ErrPermission
	// Explicit actions take a snapshot, but a skipped predicate stays silent.
	status, out, diag := runScript(t, ws, "find /project/a -newer /ref -size +0c -print")
	if status != 0 || out != "" || diag != "" || provider.reads != 1 {
		t.Fatalf("skipped: status %d, stdout %q, stderr %q, reads %d", status, out, diag, provider.reads)
	}
	provider.reads = 0
	status, out, diag = runScript(t, ws, "LC_ALL=C find /project/a -size +0c -o -empty -o -print")
	if status != 1 || out != "/project/a\n" || diag != "find: '/project/a': Permission denied\n" || provider.reads != 1 {
		t.Errorf("repeated: status %d, stdout %q, stderr %q, reads %d", status, out, diag, provider.reads)
	}
}

func TestFindStatBeforeDiagnostic(t *testing.T) {
	const command = "LC_ALL=C find /project/a -size +0c -o -newer /ref"
	t.Run("pipeline", func(t *testing.T) {
		ws, provider := findStatFixture(t, map[string][]byte{"a": []byte("abc")})
		provider.readErr = fs.ErrPermission
		// Fill the pipe so writing the diagnostic lets the reader touch a.
		// Only the diagnostic should reach wc, since a started older than ref.
		script := fmt.Sprintf("set -o pipefail; { printf '%%*s' %d ''; %s 2>&1; } | { touch /project/a; wc -l; }", pipeCapacity, command)
		status, out, diag := runScript(t, ws, script)
		if status != 1 || out != "1\n" || diag != "" || provider.reads != 1 {
			t.Errorf("status %d, stdout %q, stderr %q, reads %d", status, out, diag, provider.reads)
		}
	})
	t.Run("redirect", func(t *testing.T) {
		ws, provider := findStatFixture(t, map[string][]byte{"a": []byte("abc")})
		// Fail the size check, then allow the redirect to append to a.
		provider.readErr, provider.failOnce = fs.ErrPermission, true
		status, out, diag := runScript(t, ws, command+" 2>>/project/a")
		if status != 1 || out != "" || diag != "" {
			t.Errorf("status %d, stdout %q, stderr %q", status, out, diag)
		}
		data, err := ws.ReadBlob(t.Context(), "/project/a")
		if err != nil || string(data) != "abcfind: '/project/a': Permission denied\n" {
			t.Errorf("redirected file %q, error %v", data, err)
		}
	})
}

func BenchmarkFindNewerSize(b *testing.B) {
	files := make(map[string][]byte)
	for i := range 100 {
		files[fmt.Sprintf("file%03d", i)] = make([]byte, 32<<10)
	}
	ws, provider := findStatFixture(b, files)
	engine := New()
	run := func() {
		status, err := engine.Run(b.Context(), ws, "find /project -type f -newer /ref -size +0c", io.Discard, io.Discard)
		if err != nil || status != 0 {
			b.Fatalf("find: status %d, error %v", status, err)
		}
	}
	run() // Warm the object cache before timing.
	provider.reads = 0
	for b.Loop() {
		run()
	}
	b.ReportMetric(float64(provider.reads)/float64(b.N), "reads/op")
}
