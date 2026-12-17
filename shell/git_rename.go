package shell

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"path"
	"slices"
)

// Rename detection follows git's diffcore-rename with its defaults
// (diff.renames=true, -M50%, diff.renameLimit=1000): exact renames first,
// then pairs whose paths share a unique basename, then the most similar
// remaining pairs. Copies are not detected.
const (
	gitMaxScore      = 60000
	gitMinimumScore  = gitMaxScore / 2
	gitBasenameScore = gitMinimumScore + (gitMaxScore-gitMinimumScore)/2
	gitRenameLimit   = 1000
	gitRenameBytes   = 32 << 20 // content compared by inexact detection
	gitCandidates    = 4        // candidate sources kept per destination
	gitSpanHashBase  = 107927
	gitBinaryWindow  = 8000
)

// Git's buffer_is_binary examines just the first 8,000 bytes.
func gitBinary(data []byte) bool {
	return bytes.IndexByte(data[:min(len(data), gitBinaryWindow)], 0) >= 0
}

// gitDelta is one path's change between two snapshots. A rename names its
// source in from and keeps its similarity score.
type gitDelta struct {
	path     string
	from     string
	old, new gitFile
	score    int
}

// renames pairs deleted files with added files as gitRenames does and warns,
// as git does, when there are too many files for inexact detection.
func (r gitRepo) renames(ctx context.Context, deltas []gitDelta) ([]gitDelta, error) {
	out, skipped, err := gitRenames(ctx, deltas)
	if err == nil && skipped && r.call.Stderr != nil {
		err = writeText(r.call.Stderr, fmt.Sprintf("warning: exhaustive rename detection was skipped due to too many files.\nwarning: AgentFS compares at most %d by %d files and %d MiB of content for inexact renames.\n", gitRenameLimit, gitRenameLimit, gitRenameBytes>>20))
	}
	return out, err
}

// gitRenames pairs deleted files with added files. deltas must be ordered by
// path; the result keeps that order, with each rename in its destination's
// place and its source removed. skipped reports that there were too many
// files to look for renames other than exact ones.
func gitRenames(ctx context.Context, deltas []gitDelta) (_ []gitDelta, skipped bool, _ error) {
	var sources, destinations []int
	for i, delta := range deltas {
		switch gitChange(delta.old, delta.new) {
		case 'D':
			sources = append(sources, i)
		case 'A':
			destinations = append(destinations, i)
		}
	}
	if len(sources) == 0 || len(destinations) == 0 {
		return deltas, false, nil
	}
	used := make([]bool, len(sources))
	source := make([]int, len(destinations)) // index into sources, or -1
	score := make([]int, len(destinations))
	for i := range source {
		source[i] = -1
	}
	record := func(d, s, value int) {
		source[d], score[d], used[s] = s, value, true
	}
	old := func(s int) gitFile { return deltas[sources[s]].old }
	new := func(d int) gitFile { return deltas[destinations[d]].new }
	sameBase := func(s, d int) int {
		if path.Base(deltas[sources[s]].path) == path.Base(deltas[destinations[d]].path) {
			return 1
		}
		return 0
	}

	// Identical content: prefer an unused source with the same basename,
	// then the first unused source, examining at most 100 alternatives.
	for d := range destinations {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		target := new(d)
		best, bestScore, alternatives := -1, -1, 100
		for s := range sources {
			candidate := old(s)
			if !bytes.Equal(candidate.data, target.data) || candidate.mode.Type() == fs.ModeIrregular || target.mode.Type() == fs.ModeIrregular {
				continue
			}
			if (!candidate.mode.IsRegular() || !target.mode.IsRegular()) && gitMode(candidate.mode) != gitMode(target.mode) {
				continue
			}
			if used[s] {
				continue
			}
			value := 1 + sameBase(s, d)
			if value > bestScore {
				best, bestScore = s, value
				if value == 2 {
					break
				}
			}
			if alternatives--; alternatives == 0 {
				break
			}
		}
		if best >= 0 {
			record(d, best, gitMaxScore)
		}
	}

	spans := make(map[int]map[uint32]int)
	hashes := func(index int, file gitFile) map[uint32]int {
		if counts, ok := spans[index]; ok {
			return counts
		}
		counts := gitSpanHashes(file.data)
		spans[index] = counts
		return counts
	}
	similarity := func(s, d, minimum int) int {
		return gitSimilarity(old(s), new(d), minimum, func() (map[uint32]int, map[uint32]int) {
			return hashes(sources[s], old(s)), hashes(destinations[d], new(d))
		})
	}

	// A source and a destination whose basenames are each unique among the
	// remaining files are compared first, with a higher threshold.
	unique := func(names []int, skip func(int) bool) map[string]int {
		out := make(map[string]int)
		for i, index := range names {
			if skip(i) {
				continue
			}
			base := path.Base(deltas[index].path)
			if _, seen := out[base]; seen {
				out[base] = -1
			} else {
				out[base] = i
			}
		}
		return out
	}
	sourceBases := unique(sources, func(s int) bool { return used[s] })
	destinationBases := unique(destinations, func(d int) bool { return source[d] >= 0 })
	for s := range sources {
		if used[s] {
			continue
		}
		base := path.Base(deltas[sources[s]].path)
		d, ok := destinationBases[base]
		if sourceBases[base] != s || !ok || d < 0 || source[d] >= 0 {
			continue
		}
		if value := similarity(s, d, gitBasenameScore); value >= gitBasenameScore {
			record(d, s, value)
		}
	}

	// The remaining pairs, most similar first.
	var remainingSources, remainingDestinations []int
	for s := range sources {
		if !used[s] {
			remainingSources = append(remainingSources, s)
		}
	}
	for d := range destinations {
		if source[d] < 0 {
			remainingDestinations = append(remainingDestinations, d)
		}
	}
	type candidate struct{ d, s, score, nameScore int }
	compare := func(a, b candidate) int {
		switch {
		case a.d < 0:
			if b.d >= 0 {
				return 1
			}
			return 0
		case b.d < 0:
			return -1
		case a.score == b.score:
			return b.nameScore - a.nameScore
		default:
			return b.score - a.score
		}
	}
	size := 0
	for _, s := range remainingSources {
		size += len(old(s).data)
	}
	for _, d := range remainingDestinations {
		size += len(new(d).data)
	}
	n, m := len(remainingSources), len(remainingDestinations)
	skipped = n > 0 && m > 0 && (n*m > gitRenameLimit*gitRenameLimit || size > gitRenameBytes)
	if n > 0 && m > 0 && !skipped {
		matrix := make([]candidate, 0, m*gitCandidates)
		for _, d := range remainingDestinations {
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
			best := make([]candidate, gitCandidates)
			for i := range best {
				best[i].d = -1
			}
			for _, s := range remainingSources {
				option := candidate{d, s, similarity(s, d, gitMinimumScore), sameBase(s, d)}
				worst := 0
				for i := 1; i < gitCandidates; i++ {
					if compare(best[i], best[worst]) > 0 {
						worst = i
					}
				}
				if compare(best[worst], option) > 0 {
					best[worst] = option
				}
			}
			matrix = append(matrix, best...)
		}
		slices.SortStableFunc(matrix, compare)
		for _, option := range matrix {
			if option.d < 0 || option.score < gitMinimumScore {
				break
			}
			if source[option.d] >= 0 || used[option.s] {
				continue
			}
			record(option.d, option.s, option.score)
		}
	}

	renamed := make(map[int]bool)
	for d, s := range source {
		if s >= 0 {
			renamed[sources[s]] = true
			delta := &deltas[destinations[d]]
			delta.from, delta.old, delta.score = deltas[sources[s]].path, deltas[sources[s]].old, score[d]
		}
	}
	out := make([]gitDelta, 0, len(deltas)-len(renamed))
	for i, delta := range deltas {
		if !renamed[i] {
			out = append(out, delta)
		}
	}
	return out, skipped, nil
}

// gitSimilarity estimates how much of the larger file is copied from src,
// in units of gitMaxScore, as git's estimate_similarity does. Only regular
// files are compared; other renames must be exact.
func gitSimilarity(src, dst gitFile, minimum int, spans func() (map[uint32]int, map[uint32]int)) int {
	if !src.mode.IsRegular() || !dst.mode.IsRegular() {
		return 0
	}
	maxSize, baseSize := len(src.data), len(dst.data)
	if baseSize > maxSize {
		maxSize, baseSize = baseSize, maxSize
	}
	if delta := maxSize - baseSize; maxSize*(gitMaxScore-minimum) < delta*gitMaxScore {
		return 0
	}
	if len(dst.data) == 0 {
		return 0
	}
	from, to := spans()
	copied := 0
	for hash, count := range from {
		copied += min(count, to[hash])
	}
	return copied * gitMaxScore / maxSize
}

// gitSpanHashes counts the bytes of each chunk of data, keyed by the chunk's
// hash. A chunk ends after a newline or 64 bytes; text ignores the CR of CRLF.
func gitSpanHashes(data []byte) map[uint32]int {
	text := !gitBinary(data)
	counts := make(map[uint32]int)
	var accum1, accum2 uint32
	n := 0
	for i, b := range data {
		c := uint32(b)
		if text && c == '\r' && i+1 < len(data) && data[i+1] == '\n' {
			continue
		}
		previous := accum1
		accum1 = (accum1 << 7) ^ (accum2 >> 25)
		accum2 = (accum2 << 7) ^ (previous >> 25)
		accum1 += c
		n++
		if n < 64 && c != '\n' {
			continue
		}
		counts[(accum1+accum2*0x61)%gitSpanHashBase] += n
		n, accum1, accum2 = 0, 0, 0
	}
	if n > 0 {
		counts[(accum1+accum2*0x61)%gitSpanHashBase] += n
	}
	return counts
}
