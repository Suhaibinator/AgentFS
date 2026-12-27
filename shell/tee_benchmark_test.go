package shell

import (
	"bytes"
	"testing"
)

func BenchmarkTeeAppend(b *testing.B) {
	const size = 1 << 20
	const limit = 2 * size
	block := bytes.Repeat([]byte("x"), teeBlockSize)
	target := func(previous string, copies int) teeTarget {
		file := &redirectFile{limit: limit, data: []byte(previous)}
		return teeTarget{redirectWriter: redirectWriter{file: file, append: true}, copies: copies}
	}
	for _, tc := range []struct {
		name, previous string
		copies         int
		mixed          bool
	}{
		{"existing", "prefix", 1, false},
		{"repeated", "", 2, false},
		{"empty", "", 1, false},
		{"mixed", "prefix", 1, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.SetBytes(size)
			b.ReportAllocs()
			for b.Loop() {
				out := teeOutput{
					ctx: b.Context(), input: &limitedBuffer{limit: limit}, remaining: limit,
					targets: []teeTarget{target(tc.previous, tc.copies)},
					fail:    func(_ string, err error) error { return err },
				}
				if tc.mixed {
					out.targets = append(out.targets, target("", 1))
				}
				for range size / len(block) {
					if _, err := out.Write(block); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}
