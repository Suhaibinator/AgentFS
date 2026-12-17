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

func BenchmarkSearchByteOffsets(b *testing.B) {
	text := strings.Repeat("abc\xff\xc3\xa9\xff\xfe", 1<<17)
	b.SetBytes(int64(len(text)))
	b.ReportAllocs()
	for b.Loop() {
		input, offsets := encodeByteInput(text, true, rawByteBias)
		if offsets[len(input)] != len(text) {
			b.Fatal("incorrect end offset")
		}
	}
}
