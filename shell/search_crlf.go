package shell

import "bytes"

// --crlf retains LF as the physical record delimiter. In a CRLF pair the
// CR belongs to the delimiter for matching, but still counts toward byte
// offsets, previews and the raw record reported in JSON.
func (o *textSearch) subject(raw []byte, terminated bool) []byte {
	if o.crlf && terminated {
		return bytes.TrimSuffix(raw, []byte{'\r'})
	}
	return raw
}

// Untouched lines keep their original endings (including a lone LF).
// Ripgrep supplies its configured ending for generated or unfinished lines.
func (o *textSearch) outputEnd() string {
	if o.crlf {
		return "\r\n"
	}
	return o.recordEnd
}

func (o *textSearch) lineEnd(terminated, generated bool) string {
	if terminated && !generated {
		return o.recordEnd
	}
	return o.outputEnd()
}
