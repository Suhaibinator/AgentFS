package shell

import (
	"errors"
	"strconv"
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

func TestSearchTypeInvocationIsolation(t *testing.T) {
	for _, ext := range []string{"local", "other"} {
		t.Run(ext, func(t *testing.T) {
			t.Parallel()
			var options textSearch
			if err := options.editType("go:*."+ext, false); err != nil {
				t.Fatal(err)
			}
			if err := options.addType("go", true); err != nil {
				t.Fatal(err)
			}
			if err := options.resolveTypes(); err != nil {
				t.Fatal(err)
			}
			want := strings.Replace(ripgrepTypes, "go: *.go\n", "go: *.go, *."+ext+"\n", 1)
			if options.typeListing() != want {
				t.Fatal("custom file type leaked between invocations")
			}
		})
	}
}

func BenchmarkSearchTypeFilters(b *testing.B) {
	files := make([]string, 2000)
	extensions := []string{".go", ".c", ".cpp", ".txt", ".ts", ".js", ".foo", ".md", ".tar.xz", ".x", ""}
	for i := range files {
		files[i] = "filename_" + strconv.Itoa(i) + extensions[i%len(extensions)]
	}
	for _, name := range []string{"go", "cpp", "all"} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var options textSearch
				if err := options.addType(name, true); err != nil {
					b.Fatal(err)
				}
				if err := options.resolveTypes(); err != nil {
					b.Fatal(err)
				}
				for _, file := range files {
					options.fileType(file)
				}
			}
		})
	}
}
