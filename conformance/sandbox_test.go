//go:build darwin || linux

package conformance

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"
)

// oracleCommand starts a reference process that may write only beneath
// writable. On macOS the process runs under sandbox-exec with network access
// and all other file writes denied, so a mistaken case cannot modify the
// developer's machine. Linux runs happen in CI or a disposable container.
func oracleCommand(t *testing.T, ctx context.Context, writable, name string, args ...string) *exec.Cmd {
	t.Helper()
	if runtime.GOOS != "darwin" {
		return exec.CommandContext(ctx, name, args...)
	}
	resolved, err := filepath.EvalSymlinks(writable)
	if err != nil {
		t.Fatalf("resolve oracle sandbox root: %v", err)
	}
	if _, err := os.Stat("/usr/bin/sandbox-exec"); err != nil {
		t.Fatalf("sandbox-exec is required to run reference utilities on macOS: %v", err)
	}
	profile := "(version 1)\n(allow default)\n(deny network*)\n(deny file-write*)\n" +
		"(allow file-write* (subpath " + strconv.Quote(resolved) + ")" +
		" (literal \"/dev/null\") (literal \"/dev/zero\") (literal \"/dev/tty\")" +
		" (regex #\"^/dev/fd/\"))\n"
	return exec.CommandContext(ctx, "/usr/bin/sandbox-exec", append([]string{"-p", profile, name}, args...)...)
}

// TestOracleSandbox checks that a reference process cannot write outside its
// private directory.
func TestOracleSandbox(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the write sandbox applies to macOS hosts")
	}
	inside, outside := t.TempDir(), t.TempDir()
	cmd := oracleCommand(t, context.Background(), inside, "/bin/sh", "-c",
		`echo ok > "$1/in" && { echo bad > "$2/out"; test ! -e "$2/out"; }`, "sh", inside, outside)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sandboxed reference: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(inside, "in")); err != nil {
		t.Fatalf("write inside the sandbox failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "out")); !os.IsNotExist(err) {
		t.Fatalf("write outside the sandbox was not blocked: %v", err)
	}
}

// referenceAccepts reports whether a reference utility exits successfully for
// args. Callers pass only read-only arguments such as os.DevNull.
func referenceAccepts(t *testing.T, tool string, args ...string) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := oracleCommand(t, ctx, t.TempDir(), filepath.Join(unixTools, tool), args...)
	cmd.Env = []string{"PATH=" + unixTools, "LC_ALL=C"}
	boundOracleProcess(cmd)
	return cmd.Run() == nil
}
