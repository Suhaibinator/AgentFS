package shell

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestSedSubstitutionOccurrences(t *testing.T) {
	for _, tc := range []struct {
		script, input, want string
	}{
		{"s/x/Y/3", "xx", "xx"},
		{"s/x/Y/2g", "axa", "axa"},
		{"s/x/Y/2147483647", "xxx", "xxx"},
		{"s/x/Y/2", "axxbx", "axYbx"},
		{"s/xx/Y/2g", "xxxxxxx", "xxYYx"},
		{"s/x//2g", "xxxx", "x"},
		{"s/x/Y/g", "x\xffx", "Y\xffY"},
		{`s/x/<&\0\&>/2g`, "xxx", "x<xx&><xx&>"},
		{`s/\x78/\U&\E!/2g`, "xxx", "xX!X!"},
		{`/x/s//Y/2g`, "xxx", "xYY"},
		{`s/^x$/Y/g`, "xx", "xx"},
		{`s/^x/Y/g`, "xxx", "Yxx"},
		{`s/^x/Y/2`, "xxx", "xxx"},
		{`s/^x|x$/Y/g`, "xxxx", "YxxY"},
		{`s/^x|x$/Y/g`, "axxa", "axxa"},
		{`s/^x|x$|q/Y/g`, "xaaaaaqwx", "YaaaaaYwY"},
		{`s/^x|x$|q/Y/g`, "xaaaaaqqwx", "YaaaaaYYwY"},
		{`s/^x|(y)|(é)/<\1\2>/4g`, "xyéy", "xyé<y>"},
		{`s/^(x)|([z-z]?)/<\1\2>/g`, "xabcd", "<x>a<>b<>c<>d<>"},
		{`s/^x|q|$/Y/g`, "xqq", "YYY"},
		{`s/^(x)|(y)/<\2>/2g`, "xy", "x<y>"},
		{`s/^(x)|(y)/<\2>/2g`, "xyy", "x<y><y>"},
		{`s/^(x)|(y)/<\2>/2g`, "xyyy", "x<y><y><y>"},
		{`s/^|x/Y/g`, "axxb", "YaYYb"},
		{`s/xx|^/Y/g`, "xxx", "Yx"},
		{`s/^|xx/Y/2g`, "éxx\xffxx", "éY\xffY"},
		{`s/$|xx/Y/g`, "", "Y"},
		{`s/$|xx/Y/g`, "xxxx", "YY"},
		{`s/xx|$/Y/2g`, "xxéxx\xff", "xxéY\xffY"},
		{`s/(x)|$/<\1>/g`, "xxa", "<x><x>a<>"},
		{`s/x|$/Y/g`, "xxa", "YYaY"},
		{`s/x|$/Y/g`, "xxx", "YYY"},
		{`s/^|$/Y/g`, "abc", "YabcY"},
		{`s/^(é)|(x)/<\1-\2>/g`, "éx界x", "<é-><-x>界<-x>"},
		{`s/^(x)|(x)$/<\1-\2>/g`, "xéx", "<x->é<-x>"},
		{`s/.*//`, "abc", ""},
		{`s/.*//g`, "abc", ""},
		{`s/\bx/Y/g`, "xx x", "Yx Y"},
		{`s/\<([a-z])([0-9])\>/\2\1/2g`, "a1 b2 c3", "a1 2b 3c"},
		{`s/(x)(y)?/[\2\1]/2g`, "xxxy", "x[x][yx]"},
		{`s/(x|xx)/<\1>/2g`, "xxxxx", "xx<xx><x>"},
		{`s/(x)/<\1>/2g`, "x\xffx", "x\xff<x>"},
		{`s/\xff/Y/2g`, "x\xffx\xff", "x\xffxY"},
		{`s/x*/Y/2g`, "xxaxx", "xxaY"},
		{`s/(x?)/<\1>/2g`, "ab", "a<>b<>"},
		{`s/$/Y/g`, "", "Y"},
	} {
		for _, byteMode := range []bool{true, false} {
			ops, err := parseSed(tc.script, posixDialect{sed: true, extended: true, byteMode: byteMode, unicodeClasses: !byteMode})
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			call := &Call{Stdin: strings.NewReader(tc.input + "\n"), Stdout: &out}
			if err := runSed(t.Context(), call, nil, ops, false); err != nil || out.String() != tc.want+"\n" {
				t.Errorf("sed %q on %q (byte mode %t) = %q, %v, want %q", tc.script, tc.input, byteMode, out.String(), err, tc.want+"\n")
			}
		}
	}
}

func TestSedSubstitutionCancellation(t *testing.T) {
	ops, err := parseSed(`s/\<x/Y/gp`, posixDialect{sed: true, unicodeClasses: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// Interrupt the VM after the first replacement, while the current
	// pattern space is still being built.
	visits := 0
	ops[0].pattern.isWord = func(r rune) bool {
		visits++
		if visits == 10 {
			cancel()
		}
		return asciiWordRune(r)
	}
	var out bytes.Buffer
	call := &Call{Stdin: strings.NewReader(strings.Repeat("x ", 100) + "\n"), Stdout: &out}
	if err := runSed(ctx, call, nil, ops, false); !errors.Is(err, context.Canceled) || out.Len() != 0 {
		t.Fatalf("interrupted sed wrote %q, err = %v", out.String(), err)
	}
}

func BenchmarkSedSubstitution(b *testing.B) {
	const size = 1 << 20
	dense := strings.Repeat("x", size) + "\n"
	sparse := "x" + strings.Repeat("a", size-2) + "x\n"
	short := strings.Repeat("x", 1<<16) + "\n"
	for _, tc := range []struct {
		name, script, input string
	}{
		{"dense-nth", "s/x/Y/1048576", dense},
		{"dense-global", "s/x/Y/g", dense},
		{"dense-numbered-global", "s/x/Y/2g", dense},
		{"dense-regexp", "s/[xy]/Y/1048576", dense},
		{"sparse", "s/x/Y/2", sparse},
		{"missing", "s/z/Y/g", sparse},
		{"first", "s/x/Y/", strings.Repeat("example text\n", 1000)},
		{"anchored", "s/^x/Y/g", short},
		{"anchored-alternatives", "s/^x|x$/Y/g", short},
		{"late-third", "s/^x|x$|q/Y/g", short[:(1<<16)-3] + "qwx\n"},
		{"late-fourth", "s/^x|x$|q/Y/g", short[:(1<<16)-4] + "qqwx\n"},
		{"dense-begin", "s/^|x/Y/g", short},
		{"dense-end", "s/x|$/Y/g", short},
		{"delete-line", "s/.*//", short},
	} {
		b.Run(tc.name, func(b *testing.B) {
			ops, err := parseSed(tc.script, posixDialect{sed: true, extended: true, unicodeClasses: true})
			if err != nil {
				b.Fatal(err)
			}
			var in strings.Reader
			call := &Call{Stdin: &in, Stdout: io.Discard}
			b.SetBytes(int64(len(tc.input)))
			b.ReportAllocs()
			for b.Loop() {
				in.Reset(tc.input)
				if err := runSed(b.Context(), call, nil, ops, false); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
