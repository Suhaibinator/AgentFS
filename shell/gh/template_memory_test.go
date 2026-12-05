package gh

import (
	"context"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// Values built by template functions count against a memory budget, not
// only the bytes written, so a template cannot grow a string or buffer
// table rows without bound. The loops are sized so that the budget must
// stop them early: run to completion they would need hundreds of MiB.
func TestTemplateBoundsMemory(t *testing.T) {
	inv := &Invocation{Config: &Config{}}
	fields := strings.Repeat(` "x"`, 1000)
	cases := []struct{ tmpl, err string }{
		{`{{$x := "a"}}{{range 28}}{{$x = printf "%s%s" $x $x}}{{end}}{{len $x}}`, "template exceeded its memory limit"},
		{`{{$x := "a"}}{{range 28}}{{$x = printf "%v%v" $x $x}}{{end}}{{len $x}}`, "template exceeded its memory limit"},
		{`{{$x := "a"}}{{range 28}}{{$x = print $x $x}}{{end}}{{len $x}}`, "template exceeded its memory limit"},
		{`{{$x := "a"}}{{range 28}}{{$x = println $x $x}}{{end}}{{len $x}}`, "template exceeded its memory limit"},
		{`{{$x := "<"}}{{range 28}}{{$x = html $x $x}}{{end}}{{len $x}}`, "template exceeded its memory limit"},
		{`{{$x := "<"}}{{range 28}}{{$x = js $x $x}}{{end}}{{len $x}}`, "template exceeded its memory limit"},
		{`{{$x := "<"}}{{range 28}}{{$x = urlquery $x $x}}{{end}}{{len $x}}`, "template exceeded its memory limit"},
		{`{{$x := "a"}}{{range 28}}{{$x = replace "a" "aa" $x}}{{end}}{{len $x}}`, "template output exceeded"},
		{`{{$x := "a"}}{{range 20}}{{$x = printf "%s%s" $x $x}}{{end}}{{range 1000}}{{$y := printf "%q" $x}}{{end}}`, "template exceeded its memory limit"},
		{`{{range $i := 20000}}{{tablerow` + fields + `}}{{end}}done`, "template table exceeded"},
		{`{{range $i := 200000}}{{tablerow "` + strings.Repeat("y", 1000) + `"}}{{end}}done`, "template output exceeded"},
	}
	for _, tc := range cases {
		t.Run(tc.tmpl[:min(len(tc.tmpl), 70)], func(t *testing.T) {
			runtime.GC()
			var before runtime.MemStats
			runtime.ReadMemStats(&before)
			done := make(chan struct{})
			var peak uint64
			var wg sync.WaitGroup
			wg.Go(func() {
				var stats runtime.MemStats
				for {
					select {
					case <-done:
						return
					case <-time.After(2 * time.Millisecond):
					}
					runtime.ReadMemStats(&stats)
					peak = max(peak, stats.HeapAlloc)
				}
			})
			var out strings.Builder
			start := time.Now()
			err := executeTemplate(context.Background(), &out, tc.tmpl, []any{}, inv)
			elapsed := time.Since(start)
			close(done)
			wg.Wait()
			var after runtime.MemStats
			runtime.ReadMemStats(&after)
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("error = %v, want %q (output %d bytes)", err, tc.err, out.Len())
			}
			// The allocation bound below is what proves the budget stops a
			// template early: unbounded, these cases allocate gigabytes. The
			// time bound only catches a runaway loop. It is generous because
			// a budget-limited case still takes about 5s under -race on CI's
			// macOS runners, against well over a minute unbounded.
			if elapsed > 30*time.Second {
				t.Errorf("took %s", elapsed)
			}
			growth := int64(peak) - int64(before.HeapAlloc)
			if growth > 160<<20 {
				t.Errorf("heap grew by %d MiB", growth>>20)
			}
			allocated := after.TotalAlloc - before.TotalAlloc
			if allocated > 400<<20 {
				t.Errorf("allocated %d MiB", allocated>>20)
			}
			t.Logf("%v after %s, heap +%d MiB, allocated %d MiB", err, elapsed.Round(time.Millisecond), max(growth, 0)>>20, allocated>>20)
		})
	}
}

// Ordinary uses of the functions the budget covers keep working.
func TestTemplateBoundedFunctionsStillWork(t *testing.T) {
	inv := &Invocation{Config: &Config{}}
	data := []any{map[string]any{"n": 7.0, "s": "a<b", "l": []any{"x", 1.5}}}
	for tmpl, want := range map[string]string{
		`{{range .}}{{print .n .s}}{{end}}`:                       "7a<b",
		`{{range .}}{{print 1 2}}{{end}}`:                         "1 2",
		`{{range .}}{{println .s}}{{end}}`:                        "a<b\n",
		`{{range .}}{{html .s}}|{{js .s}}|{{urlquery .s}}{{end}}`: "a&lt;b|a\\u003Cb|a%3Cb",
		`{{range .}}{{printf "%v %q %x" .l .s .s}}{{end}}`:        `[x 1.5] "a<b" 613c62`,
		`{{range .}}{{.s | printf "%-5s|"}}{{end}}`:               "a<b  |",
		`{{range .}}{{printf "%d" 1 2}}{{end}}`:                   "1%!(EXTRA int=2)",
	} {
		var out strings.Builder
		if err := executeTemplate(context.Background(), &out, tmpl, data, inv); err != nil || out.String() != want {
			t.Errorf("%s: got %q, %v; want %q", tmpl, out.String(), err, want)
		}
	}
}
