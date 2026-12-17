package shell

import (
	"bytes"
	"fmt"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/htmlindex"
	"golang.org/x/text/encoding/unicode"
)

// Ripgrep accepts WHATWG encoding labels. Auto mode leaves unmarked data
// alone, including non-UTF-8 bytes. "none" disables BOM handling as well.
type searchEncoding struct {
	raw      bool
	fallback encoding.Encoding
}

func (e *searchEncoding) set(flag, label string) error {
	*e = searchEncoding{}
	switch label {
	case "none":
		e.raw = true
	case "auto":
	default:
		codec, err := htmlindex.Get(label)
		if err != nil {
			return fmt.Errorf("error parsing flag %s: grep config error: unknown encoding: %s", flag, label)
		}
		e.fallback = codec
	}
	return nil
}

// Decode before binary detection, literal prefiltering and computing match
// positions. A UTF-16 BOM overrides an explicitly requested encoding.
func (e searchEncoding) decode(data []byte) ([]byte, bool, error) {
	if e.raw {
		return data, false, nil
	}
	codec := e.fallback
	bom := true
	switch {
	case bytes.HasPrefix(data, []byte(utf8BOM)):
		data = data[len(utf8BOM):]
	case bytes.HasPrefix(data, []byte{0xff, 0xfe}):
		data = data[2:]
		codec = unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM)
	case bytes.HasPrefix(data, []byte{0xfe, 0xff}):
		data = data[2:]
		codec = unicode.UTF16(unicode.BigEndian, unicode.IgnoreBOM)
	default:
		bom = false
	}
	if codec == nil {
		return data, bom, nil
	}
	decoded, err := codec.NewDecoder().Bytes(data)
	return decoded, bom, err
}
