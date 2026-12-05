package shell

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/vfs"
)

func TestTextOptionsAfterOperands(t *testing.T) {
	ctx := context.Background()
	workspace, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"/notes": "beta\nalpha\n", "/-Z": "literal\n"} {
		if err := workspace.WriteFile(ctx, name, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	engine := New()
	for _, command := range []string{"cat", "head", "tail", "wc", "sort", "uniq", "sed p"} {
		script := command + " notes -Z"
		t.Run(script, func(t *testing.T) {
			var out, diagnostic bytes.Buffer
			status, err := engine.Run(ctx, workspace, script, &out, &diagnostic)
			if err != nil || status == 0 || out.Len() != 0 || !strings.Contains(diagnostic.String(), "unsupported option") {
				t.Fatalf("Run(%q) = %d, %v, output %q, diagnostic %q", script, status, err, &out, &diagnostic)
			}
		})
	}
	for _, tc := range []struct {
		script, want string
	}{
		{"cat notes -- -Z", "beta\nalpha\nliteral\n"},
		{"head notes -n 1", "beta\n"},
		{"sed notes -e 's/beta/BETA/'", "BETA\nalpha\n"},
		{"sort notes -r", "beta\nalpha\n"},
		{"echo -- -e", "-- -e\n"},
		{"echo hello -E", "hello -E\n"},
	} {
		t.Run(tc.script, func(t *testing.T) {
			var out, diagnostic bytes.Buffer
			status, err := engine.Run(ctx, workspace, tc.script, &out, &diagnostic)
			if err != nil || status != 0 || out.String() != tc.want || diagnostic.Len() != 0 {
				t.Fatalf("Run(%q) = %d, %v, output %q, diagnostic %q", tc.script, status, err, &out, &diagnostic)
			}
		})
	}
}

func TestTextRejectsUnsupportedEscapesAndBackupSuffixes(t *testing.T) {
	ctx := context.Background()
	workspace, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	const original = "beta\nalpha\n"
	if err := workspace.WriteFile(ctx, "/notes", []byte(original)); err != nil {
		t.Fatal(err)
	}
	engine := New()
	for _, tc := range []struct {
		script, diagnostic string
	}{
		{"echo -e hello", "quoted heredoc"},
		{"echo -E hello", "quoted heredoc"},
		{"echo -ne hello", "quoted heredoc"},
		{"echo -n -e hello", "quoted heredoc"},
		{"sed -in 's/beta/BETA/' notes", "backup suffix"},
		{"sed -i.bak 's/beta/BETA/' notes", "backup suffix"},
		{"sed 's/beta/\\U&/' notes", "unsupported sed replacement escape"},
		{"sed -i 's/beta/\\x41/' notes", "unsupported sed replacement escape"},
		{"sed 's/beta/\\0/' notes", "unsupported sed replacement escape"},
	} {
		t.Run(tc.script, func(t *testing.T) {
			var out, diagnostic bytes.Buffer
			status, err := engine.Run(ctx, workspace, tc.script, &out, &diagnostic)
			if err != nil || status == 0 || out.Len() != 0 || !strings.Contains(diagnostic.String(), tc.diagnostic) {
				t.Fatalf("Run(%q) = %d, %v, output %q, diagnostic %q", tc.script, status, err, &out, &diagnostic)
			}
			data, err := workspace.ReadFile(ctx, "/notes")
			if err != nil || string(data) != original {
				t.Fatalf("notes = %q, %v", data, err)
			}
		})
	}
}
