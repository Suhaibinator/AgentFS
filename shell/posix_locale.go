package shell

import (
	"fmt"
	"regexp"
	"regexp/syntax"
	"runtime"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/rangetable"
)

// In glibc C.UTF-8 the three non-breaking spaces and U+0085 do
// not count as whitespace. The line and paragraph separators belong to
// [:space:] only. Both classes also include their ASCII members.
const posixExtraBlanks = `\x{1680}\x{2000}-\x{2006}\x{2008}-\x{200A}\x{205F}\x{3000}`

// The reference glibc uses Unicode 16. Its C.UTF-8 locale reserves [:digit:]
// for ASCII. All other decimal digits and the Other_Alphabetic marks and
// symbols belong to [:alpha:], so they must be excluded from [:punct:].
var (
	posixAssigned = rangetable.Assigned("16.0.0")
	posixAlnum    = rangetable.Merge(unicode.L, unicode.Nl, unicode.Nd, unicode.Other_Alphabetic)
	posixLetters  = posixNonASCII(posixAlnum, nil)
	posixSymbols  = posixNonASCII(rangetable.Merge(unicode.M, unicode.P, unicode.S, unicode.Cf, unicode.No),
		unicode.Other_Alphabetic) + `\p{Co}`
	// glibc includes titlecase letters in upper. The four titlecase
	// digraphs with separate uppercase forms also count as lower.
	// U+0295 changed from Ll to Lo after Unicode 16.
	posixUpper = posixNonASCII(rangetable.Merge(unicode.Lu, unicode.Lt, unicode.Other_Uppercase), nil)
	posixLower = posixNonASCII(rangetable.Merge(unicode.Ll, unicode.Other_Lowercase), nil) +
		"\u01c5\u01c8\u01cb\u01f2\u0295"
)

// Non-breaking spaces are graphical punctuation. Other space separators
// are printable, and the line and paragraph separators are controls.
const posixNonBreaking = `\x{A0}\x{2007}\x{202F}`

var unicodePOSIXClasses = map[string]string{
	"blank": `[:blank:]` + posixExtraBlanks,
	"space": `[:space:]` + posixExtraBlanks + `\x{2028}\x{2029}`,
	"cntrl": `\p{Cc}\p{Zl}\p{Zp}`,
	"print": `[:print:]\p{Zs}` + posixLetters + posixSymbols,
	"graph": `[:graph:]` + posixLetters + posixSymbols + posixNonBreaking,
	"punct": `[:punct:]` + posixSymbols + posixNonBreaking,
	"alpha": `[:alpha:]` + posixLetters,
	"upper": `[:upper:]` + posixUpper,
	"lower": `[:lower:]` + posixLower,
	"alnum": `[:alnum:]` + posixLetters,
}

// Build compact ranges once for use inside larger, possibly negated
// bracket expressions. All regex metacharacters are ASCII.
func posixNonASCII(table, exclude *unicode.RangeTable) string {
	var members strings.Builder
	var first, last rune
	flush := func() {
		if last > first {
			members.WriteByte('-')
			members.WriteRune(last)
		}
	}
	rangetable.Visit(table, func(r rune) {
		if r < utf8.RuneSelf || !unicode.Is(posixAssigned, r) || exclude != nil && unicode.Is(exclude, r) {
			return
		}
		if r != last+1 {
			flush()
			members.WriteRune(r)
			first = r
		}
		last = r
	})
	flush()
	return members.String()
}

func decodePOSIXRune(text string, byteMode bool) (rune, int) {
	if byteMode {
		return rune(text[0]), 1
	}
	return utf8.DecodeRuneInString(text)
}

func posixFixedPattern(text string, utf8Locale, ignoreCase bool) string {
	var pattern strings.Builder
	dialect := posixDialect{byteMode: !utf8Locale, unicodeClasses: utf8Locale, ignoreCase: ignoreCase}
	for text != "" {
		r, size := decodePOSIXRune(text, dialect.byteMode)
		pattern.WriteString(posixRunePattern(r, dialect))
		text = text[size:]
	}
	return pattern.String()
}

func posixRunePattern(r rune, dialect posixDialect) string {
	literal := regexp.QuoteMeta(string(r))
	if !dialect.ignoreCase {
		return literal
	}
	if !dialect.unicodeClasses && !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
		return literal
	}
	if !dialect.unicodeClasses || runtime.GOOS == "darwin" || r == 'k' || r == 'K' || r == 'K' {
		upper, lower := unicode.ToUpper(r), unicode.ToLower(r)
		if upper == r && lower == r || runtime.GOOS != "darwin" && r == 'K' {
			return literal
		}
		return fmt.Sprintf(`[\x{%X}\x{%X}\x{%X}]`, r, upper, lower)
	}
	return "(?i:" + literal + ")"
}

func classContains(class *syntax.Regexp, r rune) bool {
	switch class.Op {
	case syntax.OpLiteral:
		return len(class.Rune) == 1 && class.Rune[0] == r
	case syntax.OpCharClass:
		n := sort.Search(len(class.Rune)/2, func(i int) bool { return class.Rune[2*i+1] >= r })
		return n < len(class.Rune)/2 && class.Rune[2*n] <= r
	case syntax.OpAnyChar:
		return true
	case syntax.OpAnyCharNotNL:
		return r != '\n'
	}
	return false
}

// Fold bracket members before negation. In the C locale, only ASCII case
// pairs are equivalent. UTF-8 uses Go folding without equating K and the
// Kelvin sign when only one of them was included in the original class.
func foldPOSIXBracket(class string, dialect posixDialect) string {
	if !dialect.ignoreCase {
		return class
	}
	negated := strings.HasPrefix(class, "[^")
	positive := class
	if negated {
		positive = "[" + class[2:]
	}
	parsed, err := syntax.Parse(positive, syntax.Perl)
	if err != nil {
		return class
	}
	if !dialect.unicodeClasses {
		var extra strings.Builder
		for lower := 'a'; lower <= 'z'; lower++ {
			upper := lower - 'a' + 'A'
			hasLower, hasUpper := classContains(parsed, lower), classContains(parsed, upper)
			switch {
			case hasLower && !hasUpper:
				extra.WriteRune(upper)
			case hasUpper && !hasLower:
				extra.WriteRune(lower)
			}
		}
		return class[:len(class)-1] + extra.String() + "]"
	}

	latin := classContains(parsed, 'k') || classContains(parsed, 'K')
	kelvin := classContains(parsed, 'K')
	if latin == kelvin {
		return "(?i:" + class + ")"
	}
	folding, err := syntax.Parse(positive, syntax.Perl|syntax.FoldCase)
	if err != nil {
		return class
	}
	var ranges []rune
	switch folding.Op {
	case syntax.OpLiteral:
		r := folding.Rune[0]
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			ranges = append(ranges, next)
		}
		ranges = append(ranges, r)
		slices.Sort(ranges)
		members := ranges
		ranges = make([]rune, 0, len(members)*2)
		for _, member := range members {
			ranges = append(ranges, member, member)
		}
	case syntax.OpCharClass:
		ranges = folding.Rune
	default:
		return "(?i:" + class + ")"
	}
	excluded := []rune{'K'}
	if kelvin {
		excluded = []rune{'K', 'k'}
	}
	return bracketWithout(ranges, negated, excluded...)
}

// bracketWithout writes inclusive pairs of endpoints, omitting the given
// members in ascending order before applying negation.
func bracketWithout(ranges []rune, negated bool, excluded ...rune) string {
	var result strings.Builder
	result.WriteByte('[')
	if negated {
		result.WriteByte('^')
	}
	writeRange := func(low, high rune) {
		if low <= high {
			fmt.Fprintf(&result, `\x{%X}`, low)
			if low < high {
				fmt.Fprintf(&result, `-\x{%X}`, high)
			}
		}
	}
	for i := 0; i < len(ranges); i += 2 {
		low, high := ranges[i], ranges[i+1]
		for _, omit := range excluded {
			if low <= omit && omit <= high {
				writeRange(low, omit-1)
				low = omit + 1
			}
		}
		writeRange(low, high)
	}
	result.WriteByte(']')
	return result.String()
}
