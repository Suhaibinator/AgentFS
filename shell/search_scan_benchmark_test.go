package shell

import (
	"bytes"
	"strings"
	"testing"
)

// Time the scanner on already loaded bytes, excluding the VFS file copy.
func BenchmarkRipgrepLiteralPrefix(b *testing.B) {
	const plain = "func sample() { return }\n"
	const hit = "func needle() { return }\n"
	rest := strings.Repeat(plain, 99_999)
	for _, tc := range []struct {
		name, flags, input, want string
	}{
		{"last", "-F", rest + hit, hit},
		{"last-numbered", "-Fn", rest + hit, "100000:" + hit},
		{"first", "-F", hit + rest, hit},
		{"dense", "-Fc", strings.Repeat(hit, 100_000), "100000\n"},
		{"miss", "-F", rest + plain, ""},
		{"single-line-4KiB", "-Fc", strings.Repeat("x", 4096) + "needle\n", "1\n"},
		{"single-line", "-Fc", strings.Repeat("x", len(rest)) + hit, "1\n"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			data := []byte(tc.input)
			var out bytes.Buffer
			call := &Call{Stdout: &out}
			options, err := parseTextSearch([]string{tc.flags, "needle"}, true)
			if err != nil {
				b.Fatal(err)
			}
			patterns, err := options.compilePatterns(call, []string{"needle"}, true, false)
			if err != nil {
				b.Fatal(err)
			}
			run := searchRun{call: call, options: &options, patterns: patterns, literal: []byte("needle"), ripgrep: true}
			search := func() {
				out.Reset()
				err := run.search(b.Context(), "source.go", data, false, true, false, nil, nil)
				if err != nil || out.String() != tc.want {
					b.Fatalf("search: error %v, output %q, want %q", err, out.String(), tc.want)
				}
			}
			search()
			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			for b.Loop() {
				search()
			}
		})
	}
}
