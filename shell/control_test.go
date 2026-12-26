package shell

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestNestedShellLimits(t *testing.T) {
	for _, tc := range []struct {
		name, script, reason string
		steps, intermediate  int
		want                 error
	}{
		{"loop", `while :; do :; done || echo escaped`, "step", 8, 0, ErrExecutionLimit},
		{"pipeline", `while :; do : | :; done || echo escaped`, "step", 8, 0, ErrExecutionLimit},
		{"function", `recur() { recur; }; recur || echo escaped`, "nesting", 1000, 0, ErrExecutionLimit},
		{"timeout nesting", strings.Repeat("timeout 0 ", maxEvaluatorDepth+1) + "true || echo escaped", "nesting", 1000, 0, ErrExecutionLimit},
		{"timeout steps", "timeout 20 timeout 10 true || echo escaped", "step", 2, 0, ErrExecutionLimit},
		{"timeout buffer", "timeout 10 echo abcde | cat || echo escaped", "4 bytes", 0, 4, ErrIntermediateLimit},
		{"xargs nesting", strings.Repeat("xargs ", maxEvaluatorDepth+1) + "true || echo escaped", "nesting", 1000, 0, ErrExecutionLimit},
		{"xargs buffer", "xargs xargs echo abcde | cat || echo escaped", "4 bytes", 0, 4, ErrIntermediateLimit},
		{"substitution", `echo "$(echo "$(until false; do :; done)")" || echo escaped`, "step", 12, 0, ErrExecutionLimit},
		{"combined step count", `f() { echo "$(echo kept)"; }; f | cat || echo escaped`, "step", 6, 0, ErrExecutionLimit},
		{"substitution buffer", `echo "$(echo abcde)" || echo escaped`, "4 bytes", 0, 4, ErrIntermediateLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := New()
			engine.MaxSteps, engine.MaxIntermediateBytes = tc.steps, tc.intermediate
			var out, diagnostic bytes.Buffer
			status, err := engine.Run(t.Context(), syntaxWorkspace(t), tc.script, &out, &diagnostic)
			if status != 1 || !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.reason) || out.Len() != 0 {
				t.Fatalf("status %d, error %v, stdout %q, stderr %q", status, err, out.String(), diagnostic.String())
			}
		})
	}
}

func TestEngineDeadlineReachesRegisteredCommand(t *testing.T) {
	engine := New()
	engine.MaxDuration = 100 * time.Millisecond
	reached := false
	engine.Commands["wait"] = func(ctx context.Context, _ *Call) error {
		reached = true
		<-ctx.Done()
		return ctx.Err()
	}
	var out, diagnostic bytes.Buffer
	status, err := engine.Run(t.Context(), syntaxWorkspace(t), `echo "$(wait)" || echo escaped`, &out, &diagnostic)
	if !reached || status != 1 || !errors.Is(err, ErrExecutionLimit) || !strings.Contains(err.Error(), "deadline") || out.Len() != 0 {
		t.Fatalf("command reached %v, status %d, error %v, stdout %q, stderr %q", reached, status, err, out.String(), diagnostic.String())
	}
}

func TestFunctionFlowAndRedirections(t *testing.T) {
	workspace := syntaxWorkspace(t)
	status, out, diagnostic := runScript(t, workspace, `
		show() { echo "$#:$1"; return 7; } >"$2"
		show first out || echo "$?"
		cat out
		for x in value; do { echo "$x"; break; } >out; done
		cat out
		set -e
		if :; then false && echo skipped; fi
		show second out || echo "$?"
		cat out
	`)
	if status != 0 || out != "7\n2:first\nvalue\n7\n2:second\n" || diagnostic != "" {
		t.Fatalf("status %d, stdout %q, stderr %q", status, out, diagnostic)
	}
}
