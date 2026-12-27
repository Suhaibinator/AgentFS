package shell

import (
	"bytes"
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
