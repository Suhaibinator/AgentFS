package shell

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/vfs"
)

func TestFindVirtualDirectorySize(t *testing.T) {
	ws := syntaxWorkspace(t)
	for _, size := range []string{"4096c", "2048w", "8b", "4k", "1M", "+4095c", "-4097c"} {
		status, stdout, stderr := runScript(t, ws, "find dir -maxdepth 0 -size "+size)
		if status != 0 || stdout != "dir\n" || stderr != "" {
			t.Errorf("-size %s: status %d, stdout %q, stderr %q", size, status, stdout, stderr)
		}
	}
}

func TestFindExecUsesOnlyRegisteredCommands(t *testing.T) {
	engine := New()
	var calls [][]string
	engine.Commands["record"] = func(_ context.Context, call *Call) error {
		calls = append(calls, append([]string(nil), call.Args...))
		return nil
	}
	workspace := navigationFixture(t)
	var out, diagnostic bytes.Buffer
	status, err := engine.Run(t.Context(), workspace, "find /project/a.txt /project/z.go -exec record value '{}' +", &out, &diagnostic)
	if err != nil || status != 0 || out.Len() != 0 || diagnostic.Len() != 0 {
		t.Fatalf("status %d, err %v, stdout %q, stderr %q", status, err, out.String(), diagnostic.String())
	}
	if len(calls) != 1 || strings.Join(calls[0], " ") != "value /project/a.txt /project/z.go" {
		t.Fatalf("received command arguments %q", calls)
	}
	status, err = engine.Run(t.Context(), workspace, "find /project/a.txt -exec /bin/sh '{}' ';'", &out, &diagnostic)
	if err != nil || status == 0 || !strings.Contains(diagnostic.String(), "not registered") {
		t.Fatalf("status %d, err %v, stderr %q", status, err, diagnostic.String())
	}
}

func TestFindExecAndDeletePreflight(t *testing.T) {
	engine := New()
	workspace := navigationFixture(t)
	var out, diagnostic bytes.Buffer
	status, err := engine.Run(t.Context(), workspace, "find /project/a.txt -delete -bad", &out, &diagnostic)
	if err != nil || status == 0 || !strings.Contains(diagnostic.String(), "unsupported expression") {
		t.Fatalf("status %d, err %v, stderr %q", status, err, diagnostic.String())
	}
	if _, err := workspace.Stat(t.Context(), "/project/a.txt"); err != nil {
		t.Fatal("file removed before the find expression was validated:", err)
	}
	engine.MaxSteps = 1
	status, err = engine.Run(t.Context(), workspace, "find /project/a.txt -exec cat '{}' ';'", &out, &diagnostic)
	if status != 1 || !errors.Is(err, ErrExecutionLimit) {
		t.Fatalf("status %d, err %v, want nested step limit", status, err)
	}
}

func TestFindNameClassLocale(t *testing.T) {
	workspace, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := workspace.WriteFile(t.Context(), "/ö.txt", nil); err != nil {
		t.Fatal(err)
	}
	_, out, diag := runScript(t, workspace, "find . -name '[[:alpha:]].txt'; LC_ALL=C find . -name '[[:alpha:]].txt'")
	if out != "./ö.txt\n" || diag != "" {
		t.Fatalf("stdout %q, stderr %q", out, diag)
	}
}
