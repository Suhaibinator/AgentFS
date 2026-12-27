package shell

import (
	"fmt"
	"io"
	"testing"

	"github.com/Suhaibinator/AgentFS/scm"
)

// Search the same cached tree with and without local edits outside it.
// The cost of preparing a fresh search view is part of every iteration.
func BenchmarkCachedSearchOverlay(b *testing.B) {
	const count = 10_000
	data := []byte("func example() { return }\n")
	files := make(map[string][]byte, count)
	for i := range count {
		files[fmt.Sprintf("src/pkg%03d/file%03d.go", i/100, i%100)] = data
	}
	provider := scm.NewMemory()
	id, err := provider.Seed("org/project", "main", files)
	if err != nil {
		b.Fatal(err)
	}
	for _, edits := range []int{0, 1000} {
		b.Run(fmt.Sprintf("edits=%d", edits), func(b *testing.B) {
			workspace := benchmarkMount(b, provider, id)
			for i := range edits {
				if err := workspace.WriteFile(b.Context(), fmt.Sprintf("edit%04d.go", i), data); err != nil {
					b.Fatal(err)
				}
			}
			engine := New()
			run := func() {
				status, err := engine.Run(b.Context(), workspace, "rg --no-ignore -F needle src", io.Discard, io.Discard)
				if err != nil || status != 1 {
					b.Fatalf("search: %d, %v", status, err)
				}
			}
			run() // Warm the directory and blob caches.
			b.ReportAllocs()
			b.SetBytes(int64(count * len(data)))
			for b.Loop() {
				run()
			}
		})
	}
}
