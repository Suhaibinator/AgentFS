package shell

import (
	"strings"
	"testing"
)

func TestPlainArgumentsCountOnceAgainstSyntaxLimit(t *testing.T) {
	parsed, err := parseWithPolicy("echo"+strings.Repeat(" x", 2500), false)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(parsed[0].commands[0].words); got != 2501 {
		t.Fatalf("parsed %d words, want 2501", got)
	}
}
