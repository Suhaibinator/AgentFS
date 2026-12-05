package safejq

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itchyny/gojq"
)

func evaluate(t *testing.T, input any, expr string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := Evaluate(context.Background(), input, expr, &out, Limits{})
	return out.String(), err
}

// reference runs expr with plain gojq and formats results like Evaluate.
func reference(input any, expr string) (string, error) {
	query, err := gojq.Parse(expr)
	if err != nil {
		return "", err
	}
	code, err := gojq.Compile(query)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	iter := code.Run(input)
	for {
		v, ok := iter.Next()
		if !ok {
			return out.String(), nil
		}
		if err, ok := v.(error); ok {
			if halt, ok := errors.AsType[*gojq.HaltError](err); ok && halt.Value() == nil {
				return out.String(), nil
			}
			return out.String(), err
		}
		if text, ok := scalarString(v); ok {
			out.WriteString(text + "\n")
			continue
		}
		data, err := json.Marshal(v)
		if err != nil {
			return out.String(), err
		}
		out.Write(data)
		out.WriteString("\n")
	}
}

func decode(t *testing.T, text string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

const sampleJSON = `[
 {"number": 1, "title": "Fix <bug>", "labels": [{"name": "bug"}, {"name": "p1"}], "author": {"login": "octo"}, "additions": 3.5, "draft": false, "body": null},
 {"number": 2, "title": "Add feature", "labels": [], "author": {"login": "hubot"}, "additions": 10, "draft": true, "body": "x\ny"},
 {"number": 3, "title": "Docs", "labels": [{"name": "docs"}], "author": {"login": "octo"}, "additions": 0, "draft": false, "body": ""}
]`

// The sandbox must not change the meaning of ordinary filters: every
// expression gives the same output (or error) as plain gojq.
func TestSandboxMatchesGojq(t *testing.T) {
	input := decode(t, sampleJSON)
	for _, expr := range []string{
		`.`, `.[].number`, `.[] | .title`, `map(.number)`, `[.[] | select(.draft)]`,
		`.[] | select(.labels | length > 0) | .number`, `map(select(.author.login == "octo")) | length`,
		`[.[].labels[].name] | unique | join(",")`, `.[0].additions`, `.[0].body`, `.[1].draft`,
		`sort_by(.title) | map(.number)`, `group_by(.author.login) | map({key: .[0].author.login, n: length})`,
		`.[] | "\(.number)\t\(.title)"`, `.[] | @tsv "\(.number)\t\(.title)"`, `map(.title) | @csv`,
		`.[0] | to_entries | map(.key)`, `.[0] | with_entries(.value |= tostring)`, `.[0] | keys`,
		`[.[] | .number * 2, .number + 0.5, .number - 1, .number / 2, .number % 2]`,
		`[(1,2) + (10,20)]`, `[(1,2) == (1,2)]`, `.[0].title |= ascii_upcase | .[0].title`,
		`.[1].additions += 1 | .[1].additions`, `.[2].missing //= "d" | .[2].missing`, `.[0].x = 5 | .[0].x`,
		`del(.[] | select(.number == 2)) | map(.number)`, `[paths] | length`, `[leaf_paths] | length`,
		`[.[] | .labels | first(.[]?.name)]`, `[limit(2; .[])] | length`, `[.[].title | test("^F")]`,
		`[.[].title | match("[a-z]+").string]`, `.[0].title | sub("<(?<x>[a-z]+)>"; "[\(.x)]")`,
		`.[0].title | gsub("[aeiou]"; "")`, `[.[].title | splits(" ")]`, `.[0].title | split(" ")`,
		`[.[].title | ascii_downcase | ltrimstr("fix ")]`, `.[0] | tojson`, `.[0] | tojson | fromjson | .number`,
		`[.[].number] | add`, `[.[].number] | min, max`, `reduce .[] as $p (0; . + $p.additions)`,
		`[foreach .[] as $p (0; . + 1; [., $p.number])]`, `[.[] | .number] | indices(2)`,
		`"abc" | contains("b")`, `{"a":[1,{"b":2}]} | contains({"a":[{"b":2}]})`, `[1,2] | inside([1,2,3])`,
		`[range(5)]`, `[range(0; 10; 3)]`, `[range(5)] | .[2:4]`, `"hello" | .[1:3]`, `"x" * 3`,
		`{"a":{"b":1}} * {"a":{"c":2}}`, `[[1,2],[3]] | transpose`, `[[1,[2]],3] | flatten`,
		`now | type`, `0 | todate`, `"2020-01-02T03:04:05Z" | fromdate`, `1700000000 | gmtime | mktime`,
		`1700000000 | strftime("%Y-%m-%d")`, `env | length`, `$ENV | length`, `[.[] | .number] | tostream`,
		`fromstream([.[] | .number] | tostream)`, `.[0] | pick(.author.login)`, `[splits("a")]?`,
		`try error("boom") catch .`, `try (1/0) catch .`, `.[] | .number as $n | if $n > 1 then "big" elif $n == 1 then "one" else "?" end`,
		`[.[] | {n: .number, l: [.labels[].name]}]`, `INDEX(.number) | keys`, `[.[] | .title | @base64 | @base64d]`,
		`.[0] | @html "\(.title)"`, `.[0] | @uri "\(.title)"`, `.[0] | @sh "\(.title)"`, `[.[] | .number | tostring]`,
		`"1.5" | tonumber`, `[1,[2,3]] | getpath([1,0])`, `null | setpath(["a",1]; 2)`, `{} | .a.b.c = 1`,
		`[3,1,2] | sort | bsearch(2)`, `[1,2,3] | IN(2)`, `any(.[]; .draft)`, `all(.[]; .number > 0)`,
		`[.[] | .number] | combinations(1) | length`, `[recurse | numbers] | length`, `[..] | length`,
		`walk(if type == "number" then . + 1 else . end) | .[0].number`, `[.[] | .labels | length] | add`,
		`halt`, `"x" | halt_error`, `.[0] | has("number")`, `"a,b" | split(",")`,
		`[1,2,3] | .[1:] | length`, `[.[].number] | @json`, `1 as [$a] | $a`, `{"a":1} as {$a} | $a`,
		`[.[] | .number] as [$x, $y] | $x + $y`, `[.[] | .title | ascii] | length`, `"é" | explode | implode`,
		`[.[] | .number] | map(. * 1000000000000) | add`, `9999999999999999999 * 2`, `-(.[0].number)`,
		`[1,2,3] | del(.[0,2])`, `[1,2,3] | to_entries | from_entries? // "x"`, `{"a":1} | with_entries(.key |= "k_" + .)`,
		`[.[] | .number] | .[1:] = ["x"]`, `[1,null,2] | map(values)`, `getpath(["a"])?`, `[1,2] | first, last, nth(1)`,
		`[3,2,1] | sort_by(-.)`, `[{"a":2},{"a":1}] | min_by(.a), max_by(.a), unique_by(.a)`,
		`ltrimstr("x")`, `[.[].title] | join("-")`, `"aXbXc" | [splits("X")] | length`, `"test" | test("T"; "i")`,
		`[.[] | .title | capture("(?<first>\\w+)")]`, `[.[] | .title | scan("[a-z]")] | length`,
		`.[0].labels |= map(.name)`, `.[] |= .number | add`, `map_values(.number)`, `isempty(empty)`,
		`[.[] | .number] | until(length < 2; .[1:])`, `[1 | while(. < 50; . * 2)]`, `[limit(3; repeat(1))]`,
		`[.[] | .number] | skip(1; .[])`, `[.[] | .title | utf8bytelength]`, `"x" | ascii_downcase | ascii_upcase`,
		`@text "v: \(.[0].number)"`, `.[0] | @json "v: \(.title)"`, `{} | .["a b"] = 1 | keys`,
		`[.[] | .number] | index(2), rindex(2)`, `"abcabc" | indices("bc")`, `"  x " | trim, ltrim, rtrim`,
		`"abc" | startswith("a"), endswith("c"), trimstr("a")`, `[1, "1", [1], {"a":1}, null, true] | map(type)`,
		`[1,2] | tojson | fromjson`, `infinite | isinfinite`, `nan | isnan`, `[1,2,3] | reverse`, `"abc" | reverse`,
		`[.[] | .number] | (.[0], .[1]) |= . * 10`, `[[1,2],[1,3]] | group_by(.[0]) | length`, `{"a":[1,2]} | [paths(type == "number")]`,
		`[{"a":1},{"a":null}] | map(.a // "default")`, `.[0] | .labels[0].name, .labels[1]?.name`,
		`label $out | 1, 2, break $out, 3`, `[.[] | try (.number | if . == 2 then error("two") else . end) catch "caught"]`,
		`def f(x): x * 2; [.[] | f(.number)]`, `def fac: if . <= 1 then 1 else . * (. - 1 | fac) end; 10 | fac`,
		`def addvalue(f): f as $x | map(. + $x); [[1,2],[10,20]] | addvalue(.[0])`, `$__loc__`,
		`[.[] | .number] | @sh`, `"a\tb" | @tsv "\(.)"`, `{"a":"<&>"} | @html "\(.a)"`, `error`, `error(null)`,
		`"abc" | .[1:] |= "X"`, `[1,2,3] | .[1:] |= map(. * 2)`, `toarray?`, `abs?`, `have_decnum?`,
		`getpath(["a","b"]) = 5`, `[.[] | .number] | map(select(. >= 2)) | length`, `splits`,
	} {
		want, wantErr := reference(input, expr)
		got, gotErr := evaluate(t, input, expr)
		if got != want || (gotErr == nil) != (wantErr == nil) || (gotErr != nil && gotErr.Error() != wantErr.Error()) {
			if _, ok := errors.AsType[*gojq.ParseError](wantErr); ok && gotErr != nil {
				continue // parse errors are reformatted as gh does
			}
			t.Errorf("%s\n  sandbox: %q, %v\n  gojq:    %q, %v", expr, got, gotErr, want, wantErr)
		}
	}
}

// Every adversarial expression fails promptly with a limit error and
// without growing the heap beyond a fraction of the memory limit.
func TestSandboxBoundsAdversarialExpressions(t *testing.T) {
	cases := []string{
		`[range(1e9)]`,
		`last(range(3e8))`,
		`[limit(1e9; repeat(1))]`,
		`[repeat(1)]`,
		`def f: [f]; f`,
		`def f: 1 + f; f`,
		`def f: f; f`,
		`reduce range(1e9) as $i (0; . + 1)`,
		`reduce range(1e9) as $i ([]; . + [$i])`,
		`"x" * 1e9`,
		`"x" * 1e7 | . * 100`,
		`reduce range(64) as $i ("x"; . + .)`,
		`reduce range(64) as $i ([1]; . + .)`,
		`reduce range(64) as $i ({"a":1}; {a: ., b: .}) | tojson`,
		`reduce range(64) as $i (1; [., .]) | tostring`,
		`reduce range(64) as $i (1; [., .]) | . == .`,
		`reduce range(64) as $i (1; [., .]) | flatten | length`,
		`reduce range(64) as $i (1; [., .]) | "\(.)"`,
		`reduce range(64) as $i (1; [., .]) | @base64`,
		`reduce range(64) as $i (1; [., .]) | sort`,
		`reduce range(64) as $i (1; [., .]) | add`,
		`reduce range(64) as $i (1; [., .])`,
		`reduce range(64) as $i (1; [., .]) | error`,
		`reduce range(64) as $i ("ab"; [., .]) | join(",")`,
		`reduce range(64) as $i (2; . * .)`,
		`reduce range(1e6) as $i (null; [.]) | tojson`,
		`reduce range(1e6) as $i (null; {a: .}) | . == .`,
		`.[1e9] = 1`,
		`setpath([1e9]; 1)`,
		`[1] | .[1e9] |= 1`,
		`null | pick(.[1e9])`,
		`[range(1e6)] | join("x" * 1e6)`,
		`[[range(1e4)], ([] | . as $e | [range(1e4)] | map($e))[]] | transpose`,
		`"a" * 1e6 | [match(""; "g")] | length`,
		`"a" * 1e6 | gsub(""; "x" * 1000)`,
		`"9" * 100000 | tonumber`,
		`"[" * 100000 | fromjson`,
		`[range(1e5)] as $a | $a | contains($a)`,
		`[range(3e5)] | combinations(2) | length`,
		`[range(1e6) | tostring] | sort | length`,
		`[range(200)] | [combinations(4)]`,
		`"x" * 1e7 | [range(100) as $i | . + ($i|tostring)] | length`,
		`[range(1e6)] | tostream | length`,
		`[paths] | length as $n | [range($n * 1e9)]`,
		`try ([range(1e9)]) catch "caught"`,
		`[range(1e9)] | length`,
		`try ("x" * 1e9) catch .`,
		`"a" * 30000000 | indices("a") | length`,
		`"a" * 30000000 | index("a")`,
		`"a" * 30000000 | rindex("a")`,
		`"a" * 1000000 | [range(100)] | map("a" * 1000000 | indices("a") | length)`,
	}
	for _, expr := range cases {
		t.Run(expr, func(t *testing.T) {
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
			start := time.Now()
			var out bytes.Buffer
			err := Evaluate(context.Background(), []any{1.0}, expr, &out, Limits{})
			elapsed := time.Since(start)
			close(done)
			wg.Wait()
			if err == nil {
				t.Fatalf("succeeded with %d bytes of output", out.Len())
			}
			if _, ok := errors.AsType[*LimitError](err); !ok && !strings.Contains(err.Error(), "too long") {
				t.Fatalf("error = %v, want a limit error", err)
			}
			if elapsed > 5*time.Second {
				t.Errorf("took %s", elapsed)
			}
			growth := int64(peak) - int64(before.HeapAlloc)
			if growth > 300<<20 {
				t.Errorf("heap grew by %d MiB", growth>>20)
			}
			t.Logf("%v after %s, heap +%d MiB", err, elapsed.Round(time.Millisecond), max(growth, 0)>>20)
		})
	}
}

func TestSandboxRejectsHostAccess(t *testing.T) {
	t.Setenv("AGENTFS_JQ_SECRET", "tripwire")
	for expr, want := range map[string]string{
		`input`:                    "jq function input is not supported",
		`[inputs]`:                 "jq function inputs is not supported",
		`debug`:                    "jq function debug is not supported",
		`debug("x")`:               "jq function debug is not supported",
		`stderr`:                   "jq function stderr is not supported",
		`input_filename`:           "jq function input_filename is not supported",
		`localtime`:                "jq function localtime is not supported",
		`0 | strflocaltime("%c")`:  "jq function strflocaltime is not supported",
		`modulemeta`:               "jq function modulemeta is not supported",
		`import "a" as a; .`:       "jq modules",
		`include "a"; .`:           "jq modules",
		`import "a" as $a; $a`:     "jq modules",
		`def _afs_pre: 1; 1`:       "reserved",
		`def _add(a; b): 1; 1 + 2`: "reserved",
		`1 as $__afs | 1`:          "reserved",
		`$__prog_args`:             "not supported",
	} {
		got, err := evaluate(t, nil, expr)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: output %q, error %v, want %q", expr, got, err, want)
		}
	}
	for _, expr := range []string{`env`, `$ENV`, `env.AGENTFS_JQ_SECRET`, `$ENV.HOME`, `[env[]] | length`} {
		got, err := evaluate(t, nil, expr)
		if err != nil || strings.Contains(got, "tripwire") || strings.Contains(got, "/") {
			t.Errorf("%s = %q, %v", expr, got, err)
		}
	}
}

func TestSandboxHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(20 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	err := Evaluate(ctx, nil, `last(range(1e18))`, &bytes.Buffer{}, Limits{MaxSteps: 1 << 62, MaxMemory: 1 << 62})
	if !errors.Is(err, context.Canceled) || time.Since(start) > 2*time.Second {
		t.Fatalf("error = %v after %s", err, time.Since(start))
	}
	err = Evaluate(context.Background(), nil, `last(range(1e18))`, &bytes.Buffer{}, Limits{MaxSteps: 1 << 62, MaxMemory: 1 << 62, Timeout: 30 * time.Millisecond})
	if limit, ok := errors.AsType[*LimitError](err); !ok || limit.Kind != "time" {
		t.Fatalf("timeout error = %v", err)
	}
}

func TestSandboxOutputLimit(t *testing.T) {
	err := Evaluate(context.Background(), nil, `range(100000) | "xxxxxxxxxx"`, &bytes.Buffer{}, Limits{MaxOutput: 1000})
	if limit, ok := errors.AsType[*LimitError](err); !ok || limit.Kind != "output" {
		t.Fatalf("error = %v", err)
	}
}

func TestSandboxParseErrorFormat(t *testing.T) {
	_, err := evaluate(t, nil, ".foo | ][")
	want := "failed to parse jq expression (line 1, column 8)\n    .foo | ][\n           ^  unexpected token \"]\""
	if err == nil || err.Error() != want {
		t.Fatalf("error = %q\nwant    %q", err, want)
	}
}

// Every gojq builtin is either guarded by the prelude, safe to call
// directly, or rejected, so a gojq upgrade cannot add an unguarded builtin.
func TestSandboxClassifiesEveryBuiltin(t *testing.T) {
	out, err := reference(nil, `builtins`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		if err := json.Unmarshal([]byte(line), &names); err != nil {
			t.Fatal(err)
		}
	}
	defs, err := prelude()
	if err != nil {
		t.Fatal(err)
	}
	defined := map[string]bool{}
	for _, def := range defs {
		defined[defKey(def.Name, len(def.Args))] = true
	}
	for _, name := range names {
		bare, _, _ := strings.Cut(name, "/")
		_, isRejected := rejected[bare]
		if !defined[name] && !slices.Contains(safeNatives, name) && !isRejected {
			t.Errorf("builtin %s is neither guarded, safe nor rejected", name)
		}
	}
	// Calls inside the prelude resolve to prelude definitions, safe natives,
	// or (inside the guards) the natives they wrap.
	wrapped := map[string]bool{}
	for _, spec := range wrappedNatives {
		wrapped[spec] = true
	}
	for _, def := range defs {
		if strings.HasPrefix(def.Name, "_afs_w_") {
			continue
		}
		local := map[string]bool{}
		for _, arg := range def.Args {
			local[defKey(strings.TrimPrefix(arg, "$"), 0)] = true
		}
		visitFuncs(def.Body, func(f *gojq.Func) {
			key := defKey(f.Name, len(f.Args))
			if strings.HasPrefix(f.Name, "$") || local[key] || defined[key] || slices.Contains(safeNatives, key) ||
				strings.HasPrefix(f.Name, "_afs_") {
				return
			}
			if !isLocalDefinition(def.Body, f.Name, len(f.Args)) {
				t.Errorf("prelude %s/%d calls unguarded %s", def.Name, len(def.Args), key)
			}
		})
	}
}

func isLocalDefinition(q *gojq.Query, name string, arity int) bool {
	text := q.String()
	return strings.Contains(text, fmt.Sprintf("def %s", name)) || (arity == 0 && strings.Contains(text, "$"+name))
}

func TestSandboxConcurrentUse(t *testing.T) {
	input := decode(t, sampleJSON)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				var out bytes.Buffer
				if err := Evaluate(context.Background(), input, `map(.title + "!") | join(",")`, &out, Limits{}); err != nil || out.String() != "Fix <bug>!,Add feature!,Docs!\n" {
					t.Errorf("concurrent evaluation = %q, %v", out.String(), err)
				}
			}
		})
	}
	wg.Wait()
}
