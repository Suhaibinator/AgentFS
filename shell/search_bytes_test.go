package shell

import (
	"strings"
	"testing"
)

func TestSearchUnicodeModeScopes(t *testing.T) {
	for _, tt := range []struct {
		pattern, want string
		raw           bool
	}{
		{"(?-u)abc", "abc", true},
		{"(?-u:(a|b)[)])", "(?:(a|b)[)])", true},
		{"(?-u:a)|(?u:b)", "(?-u:a)|(?u:b)", false},
		{"(?-u)(?u)abc", "abc", false},
		{"(?-u:a)b", "(?-u:a)b", false},
	} {
		if pattern, raw := leadingUnicodeMode(tt.pattern, false); pattern != tt.want || raw != tt.raw {
			t.Errorf("%q -> %q, raw=%v", tt.pattern, pattern, raw)
		}
	}
	var o textSearch
	if _, err := o.ripgrepPattern([]string{"(?-u).", "."}); err == nil {
		t.Fatal("silently applied a local byte-mode switch to another pattern")
	}
}

func TestSearchByteOffsets(t *testing.T) {
	for _, bias := range []rune{0, rawByteBias} {
		for padding := range 64 {
			text := strings.Repeat("a", padding) + strings.Repeat("\xff\x80\xc3X", 70)
			input, offsets := encodeByteInput(text, true, bias)
			original := 0
			for i := range input {
				if got := offsets.original(i); got != original {
					t.Fatalf("bias=%d, source byte %d, encoded byte %d mapped to %d", bias, original, i, got)
				}
				original++
			}
			if got := offsets.original(len(input)); got != len(text) {
				t.Fatalf("end offset %d, want %d", got, len(text))
			}
		}
	}
}

func BenchmarkSearchByteOffsets(b *testing.B) {
	text := strings.Repeat("abc\xff\xc3\xa9\xff\xfe", 1<<17)
	b.SetBytes(int64(len(text)))
	b.ReportAllocs()
	for b.Loop() {
		input, offsets := encodeByteInput(text, true, rawByteBias)
		if offsets.original(len(input)) != len(text) {
			b.Fatal("incorrect end offset")
		}
	}
}
