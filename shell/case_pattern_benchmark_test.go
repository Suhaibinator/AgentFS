package shell

import (
	"io"
	"testing"

	"github.com/Suhaibinator/AgentFS/vfs"
)

// One operation runs a fresh script, including its first compilation.
func BenchmarkCasePattern(b *testing.B) {
	for _, tc := range []struct{ name, body string }{
		{"UTF8Class", `case é$n in [[:alpha:]]*) ;; *) exit 1;; esac`},
		{"ASCIIGlob", `[[ src/$n.go == *.go ]] || exit 1`},
		{"VariableGlob", `[[ src/$n.go == src/$n.* ]] || exit 1`},
		{"Literal", `[[ main.go == main.go ]] || exit 1`},
	} {
		b.Run(tc.name, func(b *testing.B) {
			workspace, err := vfs.Open(vfs.NewState(), nil)
			if err != nil {
				b.Fatal(err)
			}
			engine := New()
			script := "LC_ALL=C.UTF-8; for n in $(seq 1 128); do " + tc.body + "; done"
			b.ReportAllocs()
			for b.Loop() {
				status, err := engine.Run(b.Context(), workspace, script, io.Discard, io.Discard)
				if status != 0 || err != nil {
					b.Fatalf("status %d, error %v", status, err)
				}
			}
		})
	}
}
