package shell

import (
	"fmt"
	"time"
)

// Only collect timings or enumerate every match when requested. In
// particular -q and -l can normally stop after the first match.
type searchStats struct {
	elapsed             time.Duration
	searches, withMatch int
	searched, printed   int64
	lines, matches      int
}

func (s *searchStats) add(f *searchStats) {
	s.elapsed += f.elapsed
	s.searches += f.searches
	s.withMatch += f.withMatch
	s.searched += f.searched
	s.printed += f.printed
	s.lines += f.lines
	s.matches += f.matches
}

func (s *searchRun) summary() error {
	if s.options.json {
		return s.jsonSummary()
	}
	v := s.stats
	return s.writeResult(fmt.Sprintf("\n%d matches\n%d matched lines\n%d files contained matches\n%d files searched\n%d bytes printed\n%d bytes searched\n%.6f seconds spent searching\n%.6f seconds\n",
		v.matches, v.lines, v.withMatch, v.searches, v.printed, v.searched, v.elapsed.Seconds(), time.Since(s.started).Seconds()))
}
