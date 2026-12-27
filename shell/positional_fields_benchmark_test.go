package shell

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Suhaibinator/AgentFS/vfs"
)

// Depth zero measures "$@" without any enclosing default operands.
func BenchmarkQuotedPositionalFields(b *testing.B) {
	workspace, err := vfs.Open(vfs.NewState(), nil)
	if err != nil {
		b.Fatal(err)
	}
	for _, count := range []int{1, 1000, 10000} {
		args := make([]string, count)
		for i := range args {
			args[i] = "a b*.txt"
		}
		for _, depth := range []int{0, 1, 8, 16} {
			b.Run(fmt.Sprintf("args=%d/depth=%d", count, depth), func(b *testing.B) {
				script := `: "P` + strings.Repeat("${x:-", depth) + "$@" + strings.Repeat("}", depth) + `S"`
				pipelines, err := parse(script)
				if err != nil {
					b.Fatal(err)
				}
				w := pipelines[0].commands[0].words[1]
				b.ReportAllocs()
				for b.Loop() {
					e := expansion{fs: workspace, positionals: args}
					fields, err := e.fields(b.Context(), w, true)
					if err != nil || len(fields) != count {
						b.Fatalf("got %d fields, error %v, want %d", len(fields), err, count)
					}
				}
			})
		}
	}
}
