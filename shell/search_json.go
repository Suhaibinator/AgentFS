package shell

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// jsonReport emits begin lazily. A search with no emitted records has
// neither begin nor end and does not contribute to the JSON summary.
type jsonReport struct {
	ctx    context.Context
	run    *searchRun
	stats  *searchStats
	path   string
	data   []byte
	binary int
	began  bool
}

// Ripgrep preserves arbitrary bytes and uses ordinary JSON escaping even
// for angle brackets in <stdin>. Go's default HTML escaping would also
// change bytes_printed.
func jsonBytes(data string) string {
	if !utf8.ValidString(data) {
		return `{"bytes":"` + base64.StdEncoding.EncodeToString([]byte(data)) + `"}`
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(data)
	return `{"text":` + strings.TrimSuffix(b.String(), "\n") + "}"
}

func (j *jsonReport) write(record string) error {
	j.stats.printed += int64(len(record))
	return j.run.writeResult(record)
}

// Emit submatches incrementally. Even an empty regex on a very long
// input does not require storing all of its match positions in memory.
func (j *jsonReport) record(kind string, line, start, end int, multiline bool) error {
	if !j.began {
		j.began = true
		if err := j.write(`{"type":"begin","data":{"path":` + j.path + "}}\n"); err != nil {
			return err
		}
	}
	end = min(end, len(j.data))
	number := "null"
	if !j.run.options.flags['N'] {
		number = strconv.Itoa(line + 1)
	}
	raw := j.data[start:end]
	if err := j.write(fmt.Sprintf(`{"type":"%s","data":{"path":%s,"lines":%s,"line_number":%s,"absolute_offset":%d,"submatches":[`, kind, j.path, jsonBytes(string(raw)), number, start)); err != nil {
		return err
	}
	terminated := bytes.HasSuffix(raw, []byte(j.run.options.recordEnd))
	if !multiline && terminated {
		raw = j.run.options.subject(raw[:len(raw)-1], true)
	}
	comma := ""
	text := string(raw)
	for lo, hi := range j.run.patterns[0].matchOffsets(j.ctx, text, terminated && !multiline) {
		if err := j.write(fmt.Sprintf(`%s{"match":%s,"start":%d,"end":%d}`, comma, jsonBytes(text[lo:hi]), lo, hi)); err != nil {
			return err
		}
		if kind == "match" && !multiline {
			j.stats.matches++
		}
		comma = ","
	}
	if err := j.ctx.Err(); err != nil {
		return err
	}
	return j.write("]}}\n")
}

// The per-file event is serialized in field order. Its own bytes are
// excluded from bytes_printed, which counts begin, match and context.
func (j *jsonReport) end() error {
	binary := "null"
	if j.binary >= 0 {
		binary = strconv.Itoa(j.binary)
	}
	v := j.stats
	return j.run.writeResult(fmt.Sprintf(`{"type":"end","data":{"path":%s,"binary_offset":%s,"stats":{"elapsed":{"secs":%d,"nanos":%d,"human":"%.6fs"},"searches":1,"searches_with_match":%d,"bytes_searched":%d,"bytes_printed":%d,"matched_lines":%d,"matches":%d}}}`+"\n",
		j.path, binary, v.elapsed/time.Second, v.elapsed%time.Second, v.elapsed.Seconds(), v.withMatch, v.searched, v.printed, v.lines, v.matches))
}

// The final event, unlike per-file events, uses lexicographic key order.
func (s *searchRun) jsonSummary() error {
	duration := func(d time.Duration) map[string]any {
		return map[string]any{"secs": d / time.Second, "nanos": d % time.Second, "human": fmt.Sprintf("%.6fs", d.Seconds())}
	}
	v := s.stats
	stats := map[string]any{
		"elapsed": duration(v.elapsed), "searches": v.searches, "searches_with_match": v.withMatch,
		"bytes_searched": v.searched, "bytes_printed": v.printed, "matched_lines": v.lines, "matches": v.matches,
	}
	out, err := json.Marshal(map[string]any{"type": "summary", "data": map[string]any{"elapsed_total": duration(time.Since(s.started)), "stats": stats}})
	if err != nil {
		return err
	}
	return s.writeResult(string(out) + "\n")
}
