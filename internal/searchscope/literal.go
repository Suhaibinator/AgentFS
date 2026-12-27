package searchscope

import (
	"bytes"
	"context"
)

// FileReader optionally serves a search read with the same checks and
// ownership as ReadFile. It may return nil data if literal.Excludes holds.
type FileReader interface {
	ReadFileForSearch(ctx context.Context, repo, commit, name string, literal Literal) ([]byte, error)
}

// Literal is a required sequence of bytes in a raw or BOM-detected search.
// Its internal type keeps the search hint private to AgentFS providers.
type Literal []byte

// Excludes reports a definite miss before copying a cached file. Removing a
// UTF-8 BOM cannot introduce a match, but decoding UTF-16 can.
func (literal Literal) Excludes(data []byte) bool {
	return len(literal) != 0 &&
		!bytes.HasPrefix(data, []byte{0xff, 0xfe}) &&
		!bytes.HasPrefix(data, []byte{0xfe, 0xff}) &&
		!bytes.Contains(data, literal)
}
