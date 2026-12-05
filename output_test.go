package agentfs

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"math"
	"strings"
	"testing"
)

func TestOutputRecordPersistsInterleavedStreams(t *testing.T) {
	recorder := NewRecorder(8)
	io.WriteString(recorder.Stderr(), "err")
	io.WriteString(recorder.Stdout(), "out")
	io.WriteString(recorder.Stderr(), "ERR")
	io.WriteString(recorder.Stdout(), "OUT")

	encoded, err := json.Marshal(recorder.Record(17))
	if err != nil {
		t.Fatal(err)
	}
	var record Record
	if err := json.Unmarshal(encoded, &record); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		stream    string
		prefix    string
		suffix    string
		discarded int64
	}{
		{"combined", "erro", "ROUT", 4},
		{"stdout", "o", "OUT", 2},
		{"stderr", "err", "R", 2},
	} {
		t.Run(tt.stream, func(t *testing.T) {
			page, err := record.Page("output-id", OutputOptions{Stream: tt.stream}, 0)
			if err != nil {
				t.Fatal(err)
			}
			if page.ExitCode != 17 || page.OutputID != "output-id" || page.Stream != tt.stream || page.Output != tt.prefix {
				t.Fatalf("unexpected output page: %+v", page)
			}
			if !page.HasMore || page.DiscardedBytes != tt.discarded || page.TotalBytes != int64(len(tt.prefix)+len(tt.suffix))+tt.discarded {
				t.Fatalf("unexpected capture metadata: %+v", page)
			}
			if page.NextOffset != int64(len(tt.prefix)) || page.GapStart != page.NextOffset || page.GapEnd != page.GapStart+tt.discarded || page.ContinueAt != page.GapEnd {
				t.Fatalf("unexpected gap or continuation: %+v", page)
			}
			for _, opts := range []OutputOptions{
				{Stream: tt.stream, Offset: page.NextOffset},
				{Stream: tt.stream, Offset: page.NextOffset + 1},
				{Stream: tt.stream, Offset: page.ContinueAt},
				{Stream: tt.stream, Tail: true},
			} {
				suffix, err := record.Page("output-id", opts, 0)
				if err != nil {
					t.Fatal(err)
				}
				if suffix.Output != tt.suffix || suffix.Offset != page.GapEnd || suffix.NextOffset != suffix.TotalBytes || suffix.HasMore || suffix.ContinueAt != 0 {
					t.Fatalf("unexpected suffix for %+v: %+v", opts, suffix)
				}
			}
		})
	}
}

func TestOutputPageLimitsSerializedResult(t *testing.T) {
	raw := strings.Repeat("<\t\n😀", 500)
	recorder := NewRecorder(len(raw))
	io.WriteString(recorder.Stdout(), raw)
	record := recorder.Record(0)
	for _, tail := range []bool{false, true} {
		page, err := record.Page("output-id", OutputOptions{Tail: tail}, MinMaxOutputBytes)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(page)
		if err != nil {
			t.Fatal(err)
		}
		if len(encoded) > MinMaxOutputBytes || page.Encoding != "utf-8" || page.Output == "" {
			t.Fatalf("undesired encoding or length %d for page %+v", len(encoded), page)
		}
		if page.Output != raw[page.Offset:page.NextOffset] {
			t.Fatalf("page offsets do not match output: %+v", page)
		}
		if tail && (page.NextOffset != int64(len(raw)) || page.HasMore) {
			t.Fatalf("tail did not return the captured end: %+v", page)
		}
		if !tail && (page.Offset != 0 || !page.HasMore) {
			t.Fatalf("head did not return a continuation: %+v", page)
		}
	}
}

func TestOutputPagesPreserveRawBytes(t *testing.T) {
	raw := []byte("hello 🌍 \xff\x80\r\n")
	recorder := NewRecorder(len(raw))
	recorder.Stderr().Write(raw)
	record := recorder.Record(0)
	var got []byte
	for offset := int64(0); offset < int64(len(raw)); {
		page, err := record.Page("output-id", OutputOptions{Offset: offset, Limit: 3, Stream: "stderr"}, 0)
		if err != nil {
			t.Fatal(err)
		}
		if page.Offset != offset || page.NextOffset <= offset || page.NextOffset-offset > 3 {
			t.Fatalf("invalid continuation: %+v", page)
		}
		data := []byte(page.Output)
		if page.Encoding == "base64" {
			data, err = base64.StdEncoding.DecodeString(page.Output)
			if err != nil {
				t.Fatal(err)
			}
		}
		got = append(got, data...)
		offset = page.NextOffset
	}
	if !bytes.Equal(got, raw) {
		t.Fatalf("paged output: got %q, want %q", got, raw)
	}
	page, err := record.Page("output-id", OutputOptions{Tail: true, Limit: 3}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if page.Output != base64.StdEncoding.EncodeToString(raw[len(raw)-3:]) || page.Encoding != "base64" {
		t.Fatalf("tail lost binary byte: %+v", page)
	}
}

func TestOutputEmptyPagesAndInvalidOptions(t *testing.T) {
	recorder := NewRecorder(1)
	io.WriteString(recorder.Stdout(), "abcd")
	record := recorder.Record(0)
	for _, options := range []OutputOptions{
		{Stream: "stderr"},
		{Offset: 4},
	} {
		page, err := record.Page("output-id", options, 0)
		if err != nil {
			t.Fatal(err)
		}
		if page.Offset != options.Offset || page.NextOffset != page.Offset || page.HasMore || page.Output != "" {
			t.Fatalf("expected an empty page: %+v", page)
		}
	}
	tail, err := record.Page("output-id", OutputOptions{Tail: true}, 0)
	if err != nil || tail.Output != "d" || tail.GapStart != 0 || tail.GapEnd != 3 {
		t.Fatalf("one-byte capture should keep the last byte: %+v, %v", tail, err)
	}
	for _, options := range []OutputOptions{
		{Stream: "stdin"},
		{Offset: -1},
		{Limit: -1},
		{Offset: 1, Tail: true},
	} {
		if _, err := record.Page("output-id", options, 0); err == nil {
			t.Fatalf("options %+v should be rejected", options)
		}
	}
	beyondEnd, err := record.Page("output-id", OutputOptions{Offset: math.MaxInt64}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if beyondEnd.Offset != 4 || beyondEnd.NextOffset != 4 || beyondEnd.HasMore || beyondEnd.Output != "" {
		t.Fatalf("seek past the end should clamp to EOF: %+v", beyondEnd)
	}
	if _, err := record.Page("output-id", OutputOptions{}, MinMaxOutputBytes-1); err == nil {
		t.Fatal("expected a below-minimum result limit to be rejected")
	}
}

func TestOutputPrefixOnlyRecordAndQuietStream(t *testing.T) {
	// A record can discard bytes without keeping a suffix.
	var prefixOnly Record
	if err := json.Unmarshal([]byte(`{"exit_code":3,"combined":"YWJj","stdout_bytes":6,"stderr_bytes":0,"captured_stderr":0}`), &prefixOnly); err != nil {
		t.Fatal(err)
	}
	recorder := NewRecorder(6)
	io.WriteString(recorder.Stdout(), "abc")
	io.WriteString(recorder.Stdout(), "def")
	io.WriteString(recorder.Stderr(), "XYZ")
	for _, record := range []*Record{&prefixOnly, recorder.Record(3)} {
		page, err := record.Page("output-id", OutputOptions{Stream: "stdout", Tail: true}, 0)
		if err != nil || page.Output != "abc" || page.GapStart != 3 || page.GapEnd != 6 || page.HasMore {
			t.Fatalf("expected the last saved stdout with a gap to EOF: %+v, %v", page, err)
		}
	}
}

func TestOutputPagesSpanAdjacentRetainedSegments(t *testing.T) {
	const stdout = "ab🌍cd"
	recorder := NewRecorder(8)
	io.WriteString(recorder.Stdout(), stdout[:4])
	io.WriteString(recorder.Stderr(), "discarded")
	io.WriteString(recorder.Stdout(), stdout[4:])
	record := recorder.Record(0)

	for _, tt := range []struct {
		opts OutputOptions
		want string
	}{
		{OutputOptions{Stream: "stdout", Tail: true, Limit: 7}, stdout[1:]},
		{OutputOptions{Stream: "stdout", Offset: 1, Limit: 6}, stdout[1:7]},
	} {
		page, err := record.Page("output-id", tt.opts, 0)
		if err != nil {
			t.Fatal(err)
		}
		if page.Output != tt.want || page.Encoding != "utf-8" || page.Offset != 1 ||
			page.NextOffset != int64(1+len(tt.want)) || page.GapEnd != 0 ||
			page.DiscardedBytes != 0 || page.HasMore == tt.opts.Tail {
			t.Fatalf("contiguous stdout for %+v: %+v", tt.opts, page)
		}
	}
}

func TestOutputOverflowTailPreservesBytesWithinJSONBudget(t *testing.T) {
	for _, tt := range []struct {
		name, ending, encoding string
	}{
		{"UTF-8", strings.Repeat("<é😀", 300), "utf-8"},
		{"binary", strings.Repeat("\x80\xff", 900), "base64"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			raw := strings.Repeat("a", 8000) + tt.ending
			recorder := NewRecorder(4096)
			io.WriteString(recorder.Stdout(), raw)
			record := recorder.Record(0)
			if len(record.Combined)+len(record.Suffix) != 4096 {
				t.Fatalf("capture exceeded its budget: %d + %d", len(record.Combined), len(record.Suffix))
			}
			page, err := record.Page("output-id", OutputOptions{Tail: true}, MinMaxOutputBytes)
			if err != nil {
				t.Fatal(err)
			}
			wire, err := json.Marshal(page)
			if err != nil || len(wire) > MinMaxOutputBytes {
				t.Fatalf("tail exceeded JSON budget: %d bytes, %v", len(wire), err)
			}
			got := page.Output
			if page.Encoding == "base64" {
				decoded, err := base64.StdEncoding.DecodeString(got)
				if err != nil {
					t.Fatal(err)
				}
				got = string(decoded)
			}
			if page.Encoding != tt.encoding || page.NextOffset != int64(len(raw)) || got != raw[page.Offset:] {
				t.Fatalf("tail does not match the original stream: offset %d to %d, encoding %s", page.Offset, page.NextOffset, page.Encoding)
			}
		})
	}
}

func TestOutputPageRejectsMalformedRecords(t *testing.T) {
	for _, record := range []Record{
		{StdoutBytes: math.MaxInt64, StderrBytes: 1},
		{StdoutBytes: -1},
		{StdoutBytes: 1, Combined: []byte("ab")},
		{StderrBytes: 1, CapturedStderr: 2, Combined: []byte("ab")},
		{StderrBytes: 1, CapturedStderr: 1, Combined: []byte("a")},
		{StderrBytes: 1, CapturedStderr: 1, Combined: []byte("a"), StderrBits: []byte{2}},
		{StderrBytes: 1, CapturedStderr: 1, Combined: []byte("a"), StderrBits: []byte{1, 0}},
	} {
		if _, err := record.Page("output-id", OutputOptions{}, 0); err == nil {
			t.Fatalf("expected malformed record to fail: %+v", record)
		}
	}
}
