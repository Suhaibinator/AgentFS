package shell

import (
	"bytes"
	"context"
	"testing"

	"github.com/Suhaibinator/AgentFS/vfs"
)

func TestRunNextStatusAndExit(t *testing.T) {
	workspace, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		t.Fatal(err)
	}
	engine := New()
	for _, c := range []struct {
		script string
		status int // the previous script's status
		stdout string
		want   int
		exited bool
	}{
		{"echo $?", 3, "3\n", 0, false},
		{"", 4, "", 4, false},
		{"true && echo $?", 1, "0\n", 0, false},
		{"exit", 5, "", 5, true},
		{"exit 6; echo no", 0, "", 6, true},
		{"if true; then exit 7; fi", 0, "", 7, true},
		{"cd /missing || exit 1", 0, "", 1, true},
		{"f() { exit 8; }; f", 0, "", 8, true},
		{"exit nope", 0, "", 2, true},
		{"echo | exit 3; echo $?", 0, "3\n", 0, false},
		{"x=$(exit 2); echo $?", 0, "2\n", 0, false},
		{"set -e; false; echo no", 0, "", 1, false},
		{"set -o bogus", 0, "", 2, false},
	} {
		var stdout, stderr bytes.Buffer
		got, exited, err := engine.RunNext(context.Background(), workspace, c.script, c.status, &stdout, &stderr)
		if err != nil || got != c.want || exited != c.exited || stdout.String() != c.stdout {
			t.Errorf("RunNext(%q, %d) = %d, exited %v, %v, stdout %q; want %d, exited %v, stdout %q",
				c.script, c.status, got, exited, err, stdout.String(), c.want, c.exited, c.stdout)
		}
	}
}
