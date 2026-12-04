package agentfs

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/bits"
	"sync"
	"unicode/utf8"
)

const (
	DefaultMaxOutputBytes  = 16 * 1024
	MinMaxOutputBytes      = 1024
	DefaultMaxCaptureBytes = 16 * 1024 * 1024
)

// OutputOptions selects a range of raw bytes within a single output stream.
// The default stream is combined. Offsets past the total stream size are
// clamped to its end. A zero Limit uses the result byte budget.
// Tail reads backward from the last saved segment and requires a zero Offset.
type OutputOptions struct {
	Offset int64  `json:"offset,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Tail   bool   `json:"tail,omitempty"`
	Stream string `json:"stream,omitempty"`
}

// Result is a bounded page of captured command output. NextOffset is an
// exclusive byte offset, and HasMore indicates whether more bytes were saved
// after it. The total includes bytes discarded when capture reached its limit.
// GapEnd identifies omitted bytes in [GapStart, GapEnd). ContinueAt is supplied
// when the next page starts beyond NextOffset.
// Decode Output from base64 when Encoding is "base64" to recover raw bytes.
type Result struct {
	ExitCode       int    `json:"exit_code"`
	OutputID       string `json:"output_id"`
	Stream         string `json:"stream"`
	Offset         int64  `json:"offset"`
	NextOffset     int64  `json:"next_offset"`
	TotalBytes     int64  `json:"total_bytes"`
	CapturedBytes  int64  `json:"captured_bytes"`
	DiscardedBytes int64  `json:"discarded_bytes"`
	Output         string `json:"output"`
	Encoding       string `json:"encoding"`
	HasMore        bool   `json:"has_more"`
	GapStart       int64  `json:"gap_start,omitempty"`
	GapEnd         int64  `json:"gap_end,omitempty"`
	ContinueAt     int64  `json:"continue_at,omitempty"`
}

// Record stores binary-safe prefix and suffix segments in write order. One bit
// per byte identifies stderr. Records written before suffix retention remain
// readable with an empty suffix.
type Record struct {
	ExitCode       int    `json:"exit_code"`
	Combined       []byte `json:"combined"`
	StderrBits     []byte `json:"stderr_bits,omitempty"`
	StdoutBytes    int64  `json:"stdout_bytes"`
	StderrBytes    int64  `json:"stderr_bytes"`
	CapturedStderr int64  `json:"captured_stderr"`
	Suffix         []byte `json:"suffix,omitempty"`
	SuffixBits     []byte `json:"suffix_bits,omitempty"`
	SuffixStderr   int64  `json:"suffix_stderr,omitempty"`
}

// Recorder captures output in write order. At the byte cap it keeps a fixed
// prefix and a rolling suffix, counting all writes in the stream totals.
type Recorder struct {
	mu       sync.Mutex
	maxBytes int
	record   Record
	overflow bool
	suffixAt int
}

func NewRecorder(maxBytes int) *Recorder {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxCaptureBytes
	}
	return &Recorder{maxBytes: maxBytes}
}

func (r *Recorder) Stdout() io.Writer { return outputWriter{recorder: r} }
func (r *Recorder) Stderr() io.Writer { return outputWriter{recorder: r, stderr: true} }

// Record takes an independent snapshot, safe to save while writers are active.
func (r *Recorder) Record(exitCode int) *Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	snapshot := r.record
	snapshot.ExitCode = exitCode
	prefixSize := len(r.record.Combined)
	if r.overflow {
		prefixSize = r.maxBytes / 2
		snapshot.Suffix, snapshot.SuffixBits, snapshot.SuffixStderr = r.snapshotSpan(r.suffixAt, r.maxBytes-prefixSize, prefixSize)
	}
	snapshot.Combined, snapshot.StderrBits, snapshot.CapturedStderr = r.snapshotSpan(0, prefixSize, 0)
	return &snapshot
}

// snapshotSpan copies contiguous bytes or unwraps the full suffix ring.
func (r *Recorder) snapshotSpan(start, size, wrapTo int) ([]byte, []byte, int64) {
	if size == 0 {
		return nil, nil, 0
	}
	data := make([]byte, size)
	copied := copy(data, r.record.Combined[start:])
	copy(data[copied:], r.record.Combined[wrapTo:])
	var markers []byte
	var stderr int64
	for i := range data {
		source := start + i
		if i >= copied {
			source = wrapTo + i - copied
		}
		if isStderrByte(r.record.StderrBits, source) {
			markers = setStderrByte(markers, i, true)
			stderr++
		}
	}
	return data, markers, stderr
}

type outputWriter struct {
	recorder *Recorder
	stderr   bool
}

func (w outputWriter) Write(p []byte) (int, error) {
	r := w.recorder
	r.mu.Lock()
	defer r.mu.Unlock()
	if w.stderr {
		r.record.StderrBytes += int64(len(p))
	} else {
		r.record.StdoutBytes += int64(len(p))
	}
	start := len(r.record.Combined)
	n := min(len(p), r.maxBytes-start)
	r.record.Combined = append(r.record.Combined, p[:n]...)
	if w.stderr {
		r.markRange(start, n, true)
	}
	if n < len(p) {
		r.writeSuffix(p[n:], w.stderr)
	}
	return len(p), nil
}

func (r *Recorder) writeSuffix(p []byte, stderr bool) {
	prefixSize := r.maxBytes / 2
	suffixSize := r.maxBytes - prefixSize
	if !r.overflow || len(p) >= suffixSize {
		r.overflow = true
		r.suffixAt = prefixSize
		if len(p) > suffixSize {
			p = p[len(p)-suffixSize:]
		}
	}
	n := copy(r.record.Combined[r.suffixAt:], p)
	r.markRange(r.suffixAt, n, stderr)
	r.suffixAt += n
	if r.suffixAt == r.maxBytes {
		r.suffixAt = prefixSize
	}
	if n < len(p) {
		copy(r.record.Combined[r.suffixAt:], p[n:])
		r.markRange(r.suffixAt, len(p)-n, stderr)
		r.suffixAt += len(p) - n
	}
}

func (r *Recorder) markRange(start, length int, stderr bool) {
	for i := start; i < start+length; i++ {
		r.record.StderrBits = setStderrByte(r.record.StderrBits, i, stderr)
	}
}

func isStderrByte(markers []byte, at int) bool {
	return at/8 < len(markers) && markers[at/8]&(1<<(at%8)) != 0
}

func setStderrByte(markers []byte, at int, isStderr bool) []byte {
	if at/8 >= len(markers) {
		if !isStderr {
			return markers
		}
		markers = append(markers, make([]byte, at/8+1-len(markers))...)
	}
	if isStderr {
		markers[at/8] |= 1 << (at % 8)
	} else {
		markers[at/8] &^= 1 << (at % 8)
	}
	return markers
}

// Page sizes the complete JSON result, including metadata and escaped text.
func (r *Record) Page(id string, opts OutputOptions, maxOutputBytes int) (Result, error) {
	if r == nil {
		return Result{}, fmt.Errorf("missing output record")
	}
	if err := r.validate(); err != nil {
		return Result{}, err
	}
	if maxOutputBytes == 0 {
		maxOutputBytes = DefaultMaxOutputBytes
	}
	if maxOutputBytes < MinMaxOutputBytes {
		return Result{}, fmt.Errorf("max output bytes must be at least %d", MinMaxOutputBytes)
	}

	page := Result{
		ExitCode: r.ExitCode, OutputID: id, Stream: opts.Stream, Encoding: "utf-8",
	}
	prefix := outputSpan{data: r.Combined, markers: r.StderrBits, stderr: r.CapturedStderr}
	suffix := outputSpan{data: r.Suffix, markers: r.SuffixBits, stderr: r.SuffixStderr}
	switch opts.Stream {
	case "", "combined":
		page.Stream = "combined"
		page.TotalBytes = r.StdoutBytes + r.StderrBytes
	case "stdout":
		page.TotalBytes = r.StdoutBytes
	case "stderr":
		page.TotalBytes = r.StderrBytes
	default:
		return Result{}, fmt.Errorf("unknown output stream %q", opts.Stream)
	}
	if opts.Limit < 0 || opts.Offset < 0 {
		return Result{}, fmt.Errorf("invalid output range")
	}
	if opts.Tail && opts.Offset != 0 {
		return Result{}, fmt.Errorf("tail cannot be combined with a nonzero offset")
	}

	prefixEnd := prefix.size(page.Stream)
	suffixStart := page.TotalBytes - suffix.size(page.Stream)
	page.CapturedBytes = prefixEnd + suffix.size(page.Stream)
	page.DiscardedBytes = page.TotalBytes - page.CapturedBytes
	if page.DiscardedBytes > 0 {
		page.GapStart, page.GapEnd = prefixEnd, suffixStart
	}

	start := min(opts.Offset, page.TotalBytes)
	selected, segmentStart, segmentEnd := prefix, int64(0), prefixEnd
	if start >= prefixEnd || (opts.Tail && suffixStart < page.TotalBytes) {
		selected, segmentStart, segmentEnd = suffix, suffixStart, page.TotalBytes
		start = max(start, segmentStart)
	}
	readRange := selected.readRange
	if prefixEnd == suffixStart && prefixEnd > 0 && suffixStart < page.TotalBytes {
		start = min(opts.Offset, page.TotalBytes)
		segmentStart, segmentEnd = 0, page.TotalBytes
		readRange = func(stream string, start, count int64) []byte {
			if start >= prefixEnd {
				return suffix.readRange(stream, start-prefixEnd, count)
			}
			prefixCount := min(count, prefixEnd-start)
			head := prefix.readRange(stream, start, prefixCount)
			if prefixCount == count {
				return head
			}
			joined := make([]byte, 0, count)
			joined = append(joined, head...)
			return append(joined, suffix.readRange(stream, 0, count-prefixCount)...)
		}
	}
	if opts.Tail {
		start = segmentStart
	}
	length := segmentEnd - start
	length = min(length, int64(maxOutputBytes))
	if opts.Limit > 0 {
		length = min(length, int64(opts.Limit))
	}
	if opts.Tail {
		start = segmentEnd - length
	}
	window := readRange(page.Stream, start-segmentStart, length)
	if int64(len(window)) != length {
		return Result{}, fmt.Errorf("output record contents do not match its byte counts")
	}

	// Prefer text when the range lands within a UTF-8 stream. Keep intentional
	// forward offsets exact. Binary pages preserve every selected byte.
	textStart, textEnd := 0, len(window)
	if opts.Tail && length > 0 && start > segmentStart && !utf8.RuneStart(window[0]) {
		contextStart := max(segmentStart, start-utf8.UTFMax+1)
		contextEnd := start + min(utf8.UTFMax-1, segmentEnd-start)
		context := readRange(page.Stream, contextStart-segmentStart, contextEnd-contextStart)
		_, runeEnd := splitOutputRune(context, int(start-contextStart))
		if runeEnd > 0 {
			textStart = runeEnd - int(start-contextStart)
		}
	}
	if !opts.Tail && length > 0 && start+length < segmentEnd {
		boundary := start + length
		contextStart := max(start, boundary-utf8.UTFMax+1)
		contextEnd := boundary + min(utf8.UTFMax-1, segmentEnd-boundary)
		context := readRange(page.Stream, contextStart-segmentStart, contextEnd-contextStart)
		runeStart, runeEnd := splitOutputRune(context, int(boundary-contextStart))
		if runeEnd > 0 {
			textEnd = int(contextStart-start) + runeStart
		}
	}
	safeText := textStart < textEnd && utf8.Valid(window[textStart:textEnd])
	if safeText {
		window = window[textStart:textEnd]
		start += int64(textStart)
	}
	render := func(n int) Result {
		from, to := 0, n
		if opts.Tail {
			from, to = len(window)-n, len(window)
		}
		if safeText && n > 0 {
			for from < to && !utf8.RuneStart(window[from]) {
				from++
			}
			for to > from && to < len(window) && !utf8.RuneStart(window[to]) {
				to--
			}
		}
		result := page
		result.Offset = start + int64(from)
		result.NextOffset = start + int64(to)
		result.HasMore = result.NextOffset < prefixEnd ||
			(suffixStart < result.TotalBytes && result.NextOffset < result.TotalBytes)
		if result.HasMore && result.NextOffset >= prefixEnd && result.NextOffset < suffixStart {
			result.ContinueAt = suffixStart
		}
		if !safeText && to > from {
			result.Encoding = "base64"
			result.Output = base64.StdEncoding.EncodeToString(window[from:to])
		} else {
			result.Output = string(window[from:to])
		}
		return result
	}
	fits := func(result Result) bool {
		encoded, err := json.Marshal(result)
		return err == nil && len(encoded) <= maxOutputBytes
	}

	best := render(0)
	if !fits(best) {
		return Result{}, fmt.Errorf("output metadata exceeds the %d-byte result limit", maxOutputBytes)
	}
	if full := render(len(window)); fits(full) {
		return full, nil
	}
	for lo, hi := 1, len(window)-1; lo <= hi; {
		n := lo + (hi-lo)/2
		candidate := render(n)
		if fits(candidate) {
			best = candidate
			lo = n + 1
		} else {
			hi = n - 1
		}
	}
	if best.NextOffset == best.Offset {
		return Result{}, fmt.Errorf("output page has no room for data within the %d-byte result limit", maxOutputBytes)
	}
	return best, nil
}

func (r *Record) validate() error {
	prefix := outputSpan{data: r.Combined, markers: r.StderrBits, stderr: r.CapturedStderr}
	suffix := outputSpan{data: r.Suffix, markers: r.SuffixBits, stderr: r.SuffixStderr}
	if err := prefix.validate(); err != nil {
		return err
	}
	if err := suffix.validate(); err != nil {
		return err
	}
	if r.StdoutBytes < 0 || r.StderrBytes < 0 || r.StdoutBytes > math.MaxInt64-r.StderrBytes {
		return fmt.Errorf("invalid output record byte counts")
	}
	if prefix.size("stdout") > r.StdoutBytes-suffix.size("stdout") ||
		prefix.size("stderr") > r.StderrBytes-suffix.size("stderr") {
		return fmt.Errorf("invalid output record byte counts")
	}
	return nil
}

type outputSpan struct {
	data    []byte
	markers []byte
	stderr  int64
}

func (s outputSpan) size(stream string) int64 {
	switch stream {
	case "stdout":
		return int64(len(s.data)) - s.stderr
	case "stderr":
		return s.stderr
	default:
		return int64(len(s.data))
	}
}

func (s outputSpan) validate() error {
	if s.stderr < 0 || s.stderr > int64(len(s.data)) {
		return fmt.Errorf("invalid output record byte counts")
	}
	maxBitBytes := len(s.data) / 8
	partialBits := len(s.data) % 8
	if partialBits != 0 {
		maxBitBytes++
	}
	if len(s.markers) > maxBitBytes {
		return fmt.Errorf("invalid output record stream markers")
	}
	if partialBits != 0 && len(s.markers) == maxBitBytes && s.markers[maxBitBytes-1]>>partialBits != 0 {
		return fmt.Errorf("invalid output record stream markers")
	}
	var markedBytes int64
	for _, markers := range s.markers {
		markedBytes += int64(bits.OnesCount8(markers))
	}
	if markedBytes != s.stderr {
		return fmt.Errorf("invalid output record stderr byte count")
	}
	return nil
}

func splitOutputRune(data []byte, offset int) (start, end int) {
	for i := offset - 1; i >= 0; i-- {
		if !utf8.RuneStart(data[i]) {
			continue
		}
		_, size := utf8.DecodeRune(data[i:])
		if i+size > offset {
			return i, i + size
		}
		break
	}
	return 0, 0
}

func (s outputSpan) readRange(stream string, start, count int64) []byte {
	if count == 0 {
		return nil
	}
	if stream == "combined" {
		return s.data[start : start+count]
	}
	output := make([]byte, 0, count)
	wantStderr := stream == "stderr"
	for i, b := range s.data {
		if isStderrByte(s.markers, i) != wantStderr {
			continue
		}
		if start > 0 {
			start--
			continue
		}
		output = append(output, b)
		if int64(len(output)) == count {
			break
		}
	}
	return output
}
