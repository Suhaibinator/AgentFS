package shell

import (
	"errors"
	"strings"
	"testing"
)

func TestSearchTypeExpansionLimit(t *testing.T) {
	var options textSearch
	if err := options.editType("local:"+strings.Repeat("x", 4096), false); err != nil {
		t.Fatal(err)
	}
	for range 16 {
		if err := options.editType("local:include:local", false); err != nil {
			t.Fatal(err)
		}
	}
	if err := options.resolveTypes(); !errors.Is(err, errTypeLimit) {
		t.Fatalf("self-includes returned %v, want %v", err, errTypeLimit)
	}
}
