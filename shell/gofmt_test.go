package shell

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"strings"
	"testing"
)

func TestGofmtReviewAndWrite(t *testing.T) {
	ws := syntaxWorkspace(t)
	const original = "package p;var i=1"
	const formatted = "package p\n\nvar i = 1\n"
	if err := ws.WriteFileMode(t.Context(), "dir/main.go", []byte(original), 0755); err != nil {
		t.Fatal(err)
	}
	const diff = "diff dir/main.go.orig dir/main.go\n--- dir/main.go.orig\n+++ dir/main.go\n" +
		"@@ -1,1 +1,3 @@\n-package p;var i=1\n\\ No newline at end of file\n+package p\n+\n+var i = 1\n"
	for _, tc := range []struct {
		script, stdout, contents string
		status                   int
	}{
		{"gofmt dir/main.go", formatted, original, 0},
		{"gofmt -l .", "dir/main.go\n", original, 0},
		{"gofmt -d .", diff, original, 1},
		{"gofmt -l -w dir", "dir/main.go\n", formatted, 0},
		{"gofmt -l -w -d dir", "", formatted, 0},
	} {
		code, out, diag := runScript(t, ws, tc.script)
		if code != tc.status || out != tc.stdout || diag != "" {
			t.Errorf("%s: status %d, out %q, diag %q", tc.script, code, out, diag)
		}
		if got, err := ws.ReadFile(t.Context(), "dir/main.go"); err != nil || string(got) != tc.contents {
			t.Fatalf("after %s: got %q, %v", tc.script, got, err)
		}
		if entry, err := ws.Stat(t.Context(), "dir/main.go"); err != nil || entry.Mode.Perm() != 0755 {
			t.Fatalf("after %s: mode %v, %v", tc.script, entry.Mode, err)
		}
	}
}

func TestGofmtWriteGuards(t *testing.T) {
	ws, _, _ := gitFixture(t)
	ctx := t.Context()
	const original = "package p;var i=1"
	for name, mode := range map[string]fs.FileMode{"valid": 0644, "readonly": 0444, "unreadable": 0200} {
		if err := ws.WriteFileMode(ctx, name, []byte(original), mode); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range map[string]string{"local": "valid", "external": "/outside"} {
		if err := ws.WriteLink(ctx, name, []byte(target), fs.ModeSymlink|0777); err != nil {
			t.Fatal(err)
		}
	}
	if err := ws.WriteFile(ctx, "broken.go", []byte("x:=1")); err != nil {
		t.Fatal(err)
	}
	for _, script := range []string{
		"gofmt -w local", "gofmt -w readonly", "gofmt -w broken.go", "gofmt -w",
		"gofmt external", "gofmt unreadable", "gofmt -unsupported valid",
	} {
		code, out, diag := runScript(t, ws, script)
		if code != 2 || out != "" || diag == "" || strings.Contains(diag, "/outside") {
			t.Errorf("%s: status %d, out %q, diag %q", script, code, out, diag)
		}
	}
	for name, want := range map[string]string{"valid": original, "readonly": original, "local": "valid", "broken.go": "x:=1"} {
		if got, err := ws.ReadBlob(ctx, name); err != nil || string(got) != want {
			t.Errorf("%s: got %q, %v", name, got, err)
		}
	}
	code, out, diag := runScript(t, ws, "gofmt local; cat broken.go | gofmt")
	if code != 0 || out != "package p\n\nvar i = 1\nx := 1" || diag != "" {
		t.Fatalf("read link and stdin fragment: status %d, out %q, diag %q", code, out, diag)
	}
}

func TestGofmtLimits(t *testing.T) {
	for _, script := range []string{"gofmt", "gofmt -w main.go"} {
		t.Run(script, func(t *testing.T) {
			const src = "package p;var i=1"
			ws := syntaxWorkspace(t)
			if err := ws.WriteFile(t.Context(), "main.go", []byte(src)); err != nil {
				t.Fatal(err)
			}
			for _, limit := range []int{len(src) - 1, len(src) + 1} {
				e := New()
				e.MaxIntermediateBytes = limit
				e.Stdin = func(string, io.Writer) io.Reader { return strings.NewReader(src) }
				var out bytes.Buffer
				code, err := e.Run(t.Context(), ws, script, &out, io.Discard)
				if code != 1 || !errors.Is(err, ErrIntermediateLimit) || out.Len() != 0 {
					t.Errorf("limit %d: status %d, error %v, output %q", limit, code, err, &out)
				}
				if got, err := ws.ReadFile(t.Context(), "main.go"); err != nil || string(got) != src {
					t.Fatalf("over limit: got %q, %v", got, err)
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if err := gofmtCommand(ctx, &Call{FS: ws, Args: []string{"-w", "main.go"}}); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled edit returned %v", err)
			}
		})
	}
}

func TestGofmtBoundsBeforeWriting(t *testing.T) {
	const n = 512
	deep := strings.Repeat("{", n) + "println(1)" + strings.Repeat("}", n)
	// An aligned block can grow to hundreds of times its input size.
	wide := "package p\nimport (\n\"b\"\n\"a\"\n)\nconst (\n" +
		strings.Repeat("X", n) + "=1\n" + strings.Repeat("X=1\n", n) + ")\n"
	for _, tc := range []struct {
		name   string
		source string
		stdin  bool
	}{
		{"deep", "package p;func f(){" + deep + "}", false},
		{"wide", wide, true},
		{"wide file", wide, false},
		{"leading indentation", strings.Repeat("\t", n) + "x:=1", true},
		{"repeated indentation", strings.Repeat("\t", 256) + strings.Repeat("x++\n", 20000), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := formatGoSource(t.Context(), "input", []byte(tc.source), tc.stdin, 8192); !errors.Is(err, ErrIntermediateLimit) {
				t.Fatalf("got %v, want a limit error", err)
			}
		})
	}
	const comment = "package p\n\n// "
	src := []byte(comment + strings.Repeat("{", n) + "\n")
	if got, err := formatGoSource(t.Context(), "input", src, false, 8192); err != nil || !bytes.Equal(got, src) {
		t.Fatalf("literal braces in comment: got %q, %v", got, err)
	}
}

func TestGofmtBuildConstraints(t *testing.T) {
	ws := syntaxWorkspace(t)
	code, out, diag := runScript(t, ws, `printf '//go:build linux\n\nvar v int\n' | gofmt`)
	if code != 2 || out != "" || !strings.Contains(diag, "package declaration") {
		t.Fatalf("fragment: status %d, out %q, diag %q", code, out, diag)
	}
	code, out, diag = runScript(t, ws, `printf '//go:build linux\n\npackage a;var v int\n' | gofmt`)
	if code != 0 || out != "//go:build linux\n\npackage a\n\nvar v int\n" || diag != "" {
		t.Fatalf("full file: status %d, out %q, diag %q", code, out, diag)
	}
}

func TestGofmtBlockCommentIndentation(t *testing.T) {
	// Check before printing, since a limit at the final writer is too late
	// to protect go/printer's internal buffer.
	const depth = 200
	lines := strings.Repeat("x\n", 50000)
	comment := "/*\n" + lines + "*/\n"
	wrap := func(s string) []byte {
		return []byte("package p;func f()" + strings.Repeat("{", depth) + "\n" + s + strings.Repeat("}", depth))
	}
	if _, err := checkGoSource(t.Context(), wrap(comment)); !errors.Is(err, ErrIntermediateLimit) {
		t.Fatalf("nested block comment: %v", err)
	}
	if allowed, err := checkGoSource(t.Context(), []byte(comment)); err != nil || allowed >= depth {
		t.Fatalf("fragment permits %d tabs per comment line: %v", allowed, err)
	}
	if _, err := checkGoSource(t.Context(), wrap("println(`"+lines+"`)\n")); err != nil {
		t.Fatalf("literal newlines in a raw string: %v", err)
	}
}

func TestGofmtImportLineWork(t *testing.T) {
	const n = 1 << 14
	for _, block := range []string{strings.Repeat("\"fmt\"\n", n), "\"fmt\"\n" + strings.Repeat("\n", n)} {
		src := "package p\nimport (\n" + block + ")\n" + strings.Repeat("var v int\n", n)
		if _, err := formatGoSource(t.Context(), "input", []byte(src), false, defaultIntermediateBytes); !errors.Is(err, ErrIntermediateLimit) {
			t.Fatalf("oversized import block: %v", err)
		}
	}
}

func TestGofmtExpressionWork(t *testing.T) {
	call := func(body string) string {
		return "x:=" + strings.Repeat("a.\nF(\n", 48) + body + "y" + strings.Repeat(",\n)", 48)
	}
	for name, src := range map[string]string{
		"binary":        "package p;var x=1" + strings.Repeat(" +\n1", maxGoTreeDepth),
		"selector":      "package p;var x=v" + strings.Repeat(".\nfield", maxGoTreeDepth),
		"build tag":     strings.Repeat("// +build linux\n", 1024) + "\npackage p\n",
		"block comment": call("/*\n" + strings.Repeat("x\n", 30000) + "*/\n"),
		"line comments": call(strings.Repeat("// x\n", 30000)),
	} {
		if _, err := formatGoSource(t.Context(), "input", []byte(src), true, defaultIntermediateBytes); !errors.Is(err, ErrIntermediateLimit) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestGofmtLinkedParent(t *testing.T) {
	ctx := t.Context()
	ws := syntaxWorkspace(t)
	if err := ws.WriteLink(ctx, "alias", []byte("dir"), fs.ModeSymlink|0777); err != nil {
		t.Fatal(err)
	}
	const src = "package p;var n=2"
	if err := ws.WriteFile(ctx, "dir/n.go", []byte(src)); err != nil {
		t.Fatal(err)
	}
	code, out, diag := runScript(t, ws, "gofmt -l alias/n.go; gofmt -w alias/n.go")
	if code != 2 || out != "alias/n.go\n" || diag == "" {
		t.Fatalf("status %d, out %q, diag %q", code, out, diag)
	}
	if got, err := ws.ReadFile(ctx, "dir/n.go"); err != nil || string(got) != src {
		t.Fatalf("write through linked parent: got %q, %v", got, err)
	}
}
