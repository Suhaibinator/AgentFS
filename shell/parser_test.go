package shell

import (
	"strings"
	"testing"
)

func TestFunctionSourceOwnsOnlyItsHereDocuments(t *testing.T) {
	script := `cat <<BEFORE; show() {
outside
BEFORE
cat
cat <<INNER; } <<OUTER; cat <<AFTER
inside $1
INNER
redirected $1
OUTER
unrelated
AFTER`
	commands, err := parse(script)
	if err != nil {
		t.Fatal(err)
	}
	source := commands[1].commands[0].function.source
	want := `show() {
cat
cat <<INNER; } <<OUTER
inside $1
INNER
redirected $1
OUTER
`
	if source != want {
		t.Fatalf("saved definition = %q, want %q", source, want)
	}
	parsed, err := parse(source)
	if err != nil || len(parsed) != 1 || parsed[0].commands[0].function.source != source {
		t.Fatalf("saved definition changed after reparsing: %v", err)
	}
}

func TestNestedSyntaxUsesSharedLimits(t *testing.T) {
	for _, test := range []struct{ script, diagnostic string }{
		{"echo " + strings.Repeat("$( )", maxTokens), "tokens"},
		{"echo " + strings.Repeat("$(", maxGroupDepth+1) + "true" + strings.Repeat(")", maxGroupDepth+1), "nested more than"},
	} {
		if _, err := parse(test.script); err == nil || !strings.Contains(err.Error(), test.diagnostic) {
			t.Errorf("parse = %v, want a %q error", err, test.diagnostic)
		}
	}
}

func TestFunctionSourcePreservesLiteralDelimiterAndCarriageReturn(t *testing.T) {
	script := "capture() { cat <<${END}; echo 'done\r'; }\nvalue=$1\r\n${END}\n"
	parsed, err := parse(script)
	if err != nil {
		t.Fatal(err)
	}
	definition := parsed[0].commands[0].function
	if definition.source != script {
		t.Fatalf("saved definition = %q, want %q", definition.source, script)
	}
	body := definition.command.group[0].commands[0].redirects[0].body
	if len(body) != 3 || body[0].value != "value=" || !body[1].variable || body[1].value != "1" || body[2].value != "\r\n" {
		t.Fatalf("here-document body = %#v", body)
	}
}
