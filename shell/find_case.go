package shell

import (
	"fmt"
	"strings"
	"sync"
	"unicode"
)

// FNM_CASEFOLD compares lowercase values. Unicode simple folding also
// equates final and ordinary sigma, and misses the dotted capital I.
type findCaseMapping struct {
	changed [][2]rune
	uppers  map[rune]string
}

var findCaseChanges = sync.OnceValue(func() findCaseMapping {
	m := findCaseMapping{uppers: make(map[rune]string)}
	for _, span := range unicode.CaseRanges {
		for r := rune(span.Lo); r <= rune(span.Hi); r++ {
			if lower := unicode.ToLower(r); lower != r {
				m.changed = append(m.changed, [2]rune{r, lower})
				m.uppers[lower] += string(r)
			}
		}
	}
	return m
})

// Write the characters whose lowercase form lies between the folded
// endpoints. C-locale high bytes are private-use runes with no case.
func writeFindFoldedRange(class *strings.Builder, low, high rune) {
	if low > high {
		return
	}
	m := findCaseChanges()
	if low == high {
		if unicode.ToLower(low) != low {
			return
		}
		fmt.Fprintf(class, `\x{%X}`, low)
		class.WriteString(m.uppers[low])
		return
	}
	start := low
	for _, pair := range m.changed {
		upper, lower := pair[0], pair[1]
		inRange := low <= upper && upper <= high
		foldsIntoRange := low <= lower && lower <= high
		switch {
		case !inRange && foldsIntoRange:
			class.WriteRune(upper)
		case inRange && !foldsIntoRange:
			if start < upper {
				fmt.Fprintf(class, `\x{%X}-\x{%X}`, start, upper-1)
			}
			start = upper + 1
		}
	}
	if start <= high {
		fmt.Fprintf(class, `\x{%X}-\x{%X}`, start, high)
	}
}
