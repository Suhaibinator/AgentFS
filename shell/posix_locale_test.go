package shell

import (
	"reflect"
	"slices"
	"testing"
)

func TestPOSIXLocaleMatching(t *testing.T) {
	for _, tc := range []struct {
		name, pattern, text string
		utf8, fold, match   bool
	}{
		{"byte mode matches escaped invalid byte", "^.$", "\xff", false, false, true},
		{"byte mode dot consumes only one byte", "^.$", "é", false, false, false},
		{"UTF8 dot consumes one letter", "^.$", "é", true, false, true},
		{"UTF8 dot cannot consume malformed byte", "a.b", "a\xffb", true, false, false},
		{"UTF8 genuine replacement character matches dot", "^.$", "\uFFFD", true, false, true},
		{"UTF8 alphabetic class", "^[[:alpha:]]$", "ö", true, false, true},
		{"UTF8 alphabetic decimal digits", "^[[:alpha:]]+$", "١７𝟙", true, false, true},
		{"UTF8 alphabetic excludes ASCII digits", "^[^_[:alpha:]]$", "1", true, false, true},
		{"UTF8 graphical space", "^[[:graph:]]$", "\u202f", true, false, true},
		{"UTF8 printable separator", "^[[:print:]]$", "\u3000", true, false, true},
		{"UTF8 control separator", "^[[:cntrl:]]$", "\u2028", true, false, true},
		{"UTF8 punctuation", "^[[:punct:]]$", "🌈", true, false, true},
		{"C alphabetic class", "^[[:alpha:]]$", "ö", false, false, false},
		{"UTF8 class range and quantifier", "^[a-c[:alpha:]]+$", "Öé", true, false, true},
		{"UTF8 shorthand word class", `^\w+$`, "café", true, false, true},
		{"UTF8 case insensitive upper class", "^[[:upper:]]$", "ö", true, true, true},
		{"C case insensitive class", "^[a-z]$", "K", false, true, true},
		{"C folding does not match Kelvin", "^k$", "K", false, true, false},
		{"UTF8 folding does not match Kelvin", "^k$", "K", true, true, false},
		{"UTF8 folding keeps literal Kelvin", "^K$", "K", true, true, true},
		{"UTF8 nonword boundary within accented word", `\Bf`, "café", true, false, true},
		{"UTF8 word boundary rejects adjacency", `\bé`, "fé", true, false, false},
		{"UTF8 word boundary at accented word start", `\bé`, "c é", true, false, true},
		{"UTF8 word ending at letter", `é\>`, "sé ", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			translated, err := translatePOSIX(tc.pattern, posixDialect{
				byteMode: !tc.utf8, unicodeClasses: tc.utf8, extended: true, ignoreCase: tc.fold,
			})
			if err != nil {
				t.Fatal(err)
			}
			pattern, err := compilePOSIXLineRegexp(translated, tc.utf8)
			if err != nil {
				t.Fatal(err)
			}
			if got := pattern.MatchString(tc.text); got != tc.match {
				t.Errorf("%q compiled as %q matches %q = %t, want %t", tc.pattern, translated, tc.text, got, tc.match)
			}
		})
	}
}

func TestPOSIXByteOffsets(t *testing.T) {
	translated, err := translatePOSIX("(.)", posixDialect{extended: true, byteMode: true})
	if err != nil {
		t.Fatal(err)
	}
	pattern, err := compilePOSIXLineRegexpMode(translated, false, true)
	if err != nil {
		t.Fatal(err)
	}
	got := slices.Collect(pattern.submatchIndices(t.Context(), "é\xff", true))
	want := [][]int{{0, 1, 0, 1}, {1, 2, 1, 2}, {2, 3, 2, 3}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("capture offsets %v, want %v", got, want)
	}
}

func TestPOSIXGrepDialect(t *testing.T) {
	for _, pattern := range []string{"a{1,2,3}", "[[:alpha:]-z]", "[a-[:alpha:]]", "[:alpha:]"} {
		if _, err := translatePOSIX(pattern, posixDialect{gnuGrep: true, extended: true}); err == nil {
			t.Errorf("accepted invalid pattern %q", pattern)
		}
	}
	warned := false
	pattern, err := translatePOSIX("a)|*b", posixDialect{
		gnuGrep: true, extended: true, warning: func(string) { warned = true },
	})
	if err != nil {
		t.Fatal(err)
	}
	matcher, err := compilePOSIXLineRegexp(pattern, false)
	if err != nil {
		t.Fatal(err)
	}
	if !warned || !matcher.MatchString("a)") || !matcher.MatchString("b") || matcher.MatchString("a") {
		t.Errorf("translated %q, warning = %t", pattern, warned)
	}
}
