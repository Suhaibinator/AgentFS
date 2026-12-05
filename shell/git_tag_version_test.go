package shell

import (
	"cmp"
	"fmt"
	"math/big"
	"math/rand"
	"slices"
	"strings"
	"testing"
)

// referenceVersionCompare states git's version:refname order as plainly as
// possible, for checking gitVersionCompare. It is slow on purpose: it cuts
// out both whole digit runs and compares integers as big numbers.
//
//   - Names compare byte by byte up to their first difference.
//   - When both names have a run of digits there, and the difference is
//     inside at least one of them, the runs decide. A run with no leading
//     zero is an integer, compared by value. A run with a leading zero is a
//     fraction and sorts before every integer; of two fractions, the one with
//     more leading zeros sorts first. The last digit of a run is never a
//     leading zero, so "0" is an integer and "00" has one leading zero.
//   - Otherwise, and when the runs tie, the differing bytes decide, and a
//     name that has ended sorts first.
func referenceVersionCompare(l, r string) int {
	if l == r {
		return 0
	}
	i := 0
	for i < len(l) && i < len(r) && l[i] == r[i] {
		i++
	}
	byteOrder := cmp.Compare(referenceByte(l, i), referenceByte(r, i))

	// The digit runs that hold position i begin together, where the digits
	// just before i begin.
	start := i
	for start > 0 && strings.IndexByte("0123456789", l[start-1]) >= 0 {
		start--
	}
	a, b := referenceDigitRun(l[start:]), referenceDigitRun(r[start:])
	shared := i - start
	if a == "" || b == "" || (len(a) == shared && len(b) == shared) {
		return byteOrder
	}

	aZeros, bZeros := referenceLeadingZeros(a), referenceLeadingZeros(b)
	switch {
	case aZeros == 0 && bZeros == 0:
		x, _ := new(big.Int).SetString(a, 10)
		y, _ := new(big.Int).SetString(b, 10)
		if c := x.Cmp(y); c != 0 {
			return c
		}
	case aZeros == 0:
		return 1 // an integer after a fraction
	case bZeros == 0:
		return -1
	case aZeros != bZeros:
		return cmp.Compare(bZeros, aZeros) // more leading zeros first
	}
	return byteOrder
}

// referenceByte returns s[i], or -1 once s has ended.
func referenceByte(s string, i int) int {
	if i < len(s) {
		return int(s[i])
	}
	return -1
}

// referenceDigitRun returns the digits that s starts with.
func referenceDigitRun(s string) string {
	end := 0
	for end < len(s) && '0' <= s[end] && s[end] <= '9' {
		end++
	}
	return s[:end]
}

// referenceLeadingZeros counts the zeros that start run, leaving out its last
// digit.
func referenceLeadingZeros(run string) int {
	head := run[:len(run)-1]
	return len(head) - len(strings.TrimLeft(head, "0"))
}

// The reference must itself agree with real git's order, or matching it
// proves nothing.
func TestReferenceVersionCompareMatchesGitOrder(t *testing.T) {
	for _, corpus := range [][]string{gitVersionOrder, gitVersionNamedOrder} {
		for i, a := range corpus {
			for j, b := range corpus {
				if got, want := sign(referenceVersionCompare(a, b)), sign(i-j); got != want {
					t.Errorf("referenceVersionCompare(%q, %q) has sign %d, want %d", a, b, got, want)
				}
			}
		}
	}
}

// versionPiece returns a random piece of a name: often a digit run, which may
// be hundreds of digits long or start with many zeros.
func versionPiece(rng *rand.Rand) string {
	switch rng.Intn(8) {
	case 0:
		return strings.Repeat("0", 1+rng.Intn(300))
	case 1:
		return strings.Repeat("0", rng.Intn(4)) + randomDigits(rng, 1+rng.Intn(300))
	case 2, 3:
		return randomDigits(rng, 1+rng.Intn(4))
	case 4:
		return strings.Repeat("0", rng.Intn(3)) + randomDigits(rng, 1+rng.Intn(3))
	default:
		return string(".-_av/"[rng.Intn(6)])
	}
}

func randomDigits(rng *rand.Rand, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = "0000123456789"[rng.Intn(13)]
	}
	return string(b)
}

func randomVersionName(rng *rand.Rand) string {
	var b strings.Builder
	for range rng.Intn(5) {
		b.WriteString(versionPiece(rng))
	}
	return b.String()
}

// versionPair returns two names that usually share a prefix, so that the
// first difference often falls inside a digit run.
func versionPair(rng *rand.Rand) (string, string) {
	l := randomVersionName(rng)
	switch rng.Intn(4) {
	case 0:
		return l, randomVersionName(rng)
	case 1:
		// Lengthen or shorten a run of zeros or digits.
		cut := rng.Intn(len(l) + 1)
		return l, l[:cut] + strings.Repeat(string("01"[rng.Intn(2)]), 1+rng.Intn(250)) + l[cut:]
	case 2:
		if l == "" {
			return l, randomVersionName(rng)
		}
		b := []byte(l)
		b[rng.Intn(len(b))] = "0019a."[rng.Intn(6)]
		return l, string(b)
	}
	cut := rng.Intn(len(l) + 1)
	return l, l[:cut] + randomVersionName(rng)
}

func checkVersionCompare(t testing.TB, l, r string) {
	got, want := sign(gitVersionCompare(l, r)), sign(referenceVersionCompare(l, r))
	if got != want {
		t.Fatalf("gitVersionCompare(%q, %q) has sign %d, reference %d", l, r, got, want)
	}
	if back := sign(gitVersionCompare(r, l)); back != -got {
		t.Fatalf("gitVersionCompare(%q, %q) has sign %d but the reverse has sign %d", l, r, got, back)
	}
}

func TestGitVersionCompareMatchesReference(t *testing.T) {
	rng := rand.New(rand.NewSource(6))
	n := 300000
	if testing.Short() {
		n = 20000
	}
	for range n {
		l, r := versionPair(rng)
		checkVersionCompare(t, l, r)
	}
	names := append(versionLikeNames(7, 300), realisticTagNames(300)...)
	for _, l := range names {
		for _, r := range names {
			checkVersionCompare(t, l, r)
		}
	}
}

func FuzzGitVersionCompare(f *testing.F) {
	for i, l := range gitVersionNamedOrder {
		f.Add(l, gitVersionNamedOrder[(i+1)%len(gitVersionNamedOrder)])
	}
	f.Add("v2", "v1"+strings.Repeat("0", 200))
	f.Add("v1."+strings.Repeat("0", 50)+"1", "v1."+strings.Repeat("0", 50)+"01")
	f.Add("x00", "x001")
	f.Add("1.0", "1.00")
	f.Fuzz(func(t *testing.T, l, r string) {
		checkVersionCompare(t, l, r)
	})
}

// realisticTagNames returns about n distinct names in the shapes release
// tags take: v1.2.3, v1.2.3-rc4 and release-2024.01.05.
func realisticTagNames(n int) []string {
	rng := rand.New(rand.NewSource(5))
	seen := map[string]bool{}
	var names []string
	for len(names) < n {
		var name string
		switch rng.Intn(3) {
		case 0:
			name = fmt.Sprintf("v%d.%d.%d", rng.Intn(4), rng.Intn(20), rng.Intn(30))
		case 1:
			name = fmt.Sprintf("v%d.%d.%d-rc%d", rng.Intn(4), rng.Intn(20), rng.Intn(30), 1+rng.Intn(12))
		default:
			name = fmt.Sprintf("release-%d.%02d.%02d", 2018+rng.Intn(8), 1+rng.Intn(12), 1+rng.Intn(28))
		}
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	rng.Shuffle(len(names), func(i, j int) { names[i], names[j] = names[j], names[i] })
	return names
}

func BenchmarkGitVersionCompare(b *testing.B) {
	longInt := "v1." + strings.Repeat("7", 200)
	longZeros := "v1." + strings.Repeat("0", 200)
	for _, tc := range []struct{ name, l, r string }{
		{"short", "v1.9", "v1.10"},
		{"long-run-right", "v2", "v1" + strings.Repeat("0", 200)},
		{"long-run-left", "v1" + strings.Repeat("0", 200), "v2"},
		{"equal-length-integers", longInt + "1", longInt + "2"},
		{"fractions", longZeros + "1", longZeros + "01"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				gitVersionCompare(tc.l, tc.r)
			}
		})
	}
	b.Run("sort-tags", func(b *testing.B) {
		names := realisticTagNames(2000)
		work := make([]string, len(names))
		b.ReportAllocs()
		for b.Loop() {
			copy(work, names)
			slices.SortFunc(work, gitVersionCompare)
		}
	})
}
