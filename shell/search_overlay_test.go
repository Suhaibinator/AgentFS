package shell

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestSearchSeesEditsAcrossPipelineHandoff(t *testing.T) {
	// The first directory is listed while pages waits in Flush. Reading
	// stdin gives that stage a turn to add a file in the second directory.
	for _, command := range []string{"rg", "grep -r"} {
		t.Run(command, func(t *testing.T) {
			script := "mkdir first last; echo match >first/a; " +
				"{ pages 2; echo match >last/b; } | " + command + " match first - last"
			var out, diagnostic bytes.Buffer
			engine := pipeEngine(new(int))
			status, err := engine.Run(t.Context(), syntaxWorkspace(t), script, &out, &diagnostic)
			const want = "first/a:match\nlast/b:match\n"
			if err != nil || status != 0 || out.String() != want || diagnostic.Len() != 0 {
				t.Fatalf("status %d, error %v, stdout %q, stderr %q", status, err, out.String(), diagnostic.String())
			}
		})
	}
}

type searchHostOutput struct {
	data    bytes.Buffer
	onWrite func()
}

func (w *searchHostOutput) Write(data []byte) (int, error) {
	if w.onWrite != nil {
		w.onWrite()
		w.onWrite = nil
	}
	return w.data.Write(data)
}

func TestSearchSeesHostEdits(t *testing.T) {
	for _, command := range []string{"rg", "grep -r"} {
		for _, stream := range []string{"stdin", "stdout"} {
			t.Run(command+"/"+stream, func(t *testing.T) {
				workspace := syntaxWorkspace(t)
				engine := New()
				var out searchHostOutput
				var diagnostic bytes.Buffer
				// Replace one file with another between directory reads.
				// The overlay size stays the same.
				edit := func() {
					if err := workspace.Remove(t.Context(), "last/old", false); err != nil {
						t.Fatal(err)
					}
					if err := workspace.WriteFile(t.Context(), "last/b", []byte("match\n")); err != nil {
						t.Fatal(err)
					}
				}
				if stream == "stdin" {
					engine.Stdin = func(string, io.Writer) io.Reader {
						edit()
						return strings.NewReader("")
					}
				} else {
					out.onWrite = edit
				}
				script := "mkdir first last; echo match >first/a; echo old >last/old; " + command + " match first - last"
				status, err := engine.Run(t.Context(), workspace, script, &out, &diagnostic)
				const want = "first/a:match\nlast/b:match\n"
				if err != nil || status != 0 || out.data.String() != want || diagnostic.Len() != 0 {
					t.Fatalf("status %d, error %v, stdout %q, stderr %q", status, err, out.data.String(), diagnostic.String())
				}
			})
		}
	}
}
