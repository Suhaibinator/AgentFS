// Package safejq evaluates jq expressions with gojq inside AgentFS's
// execution limits. Evaluation never reads the process environment, files,
// standard streams or modules, honors context cancellation between steps,
// and is bounded in steps, traversal work, estimated memory, the size and
// depth of any intermediate value, and output size. A violated limit stops
// the whole evaluation; jq's try cannot catch it.
//
// Output formatting follows GitHub CLI's --jq (go-gh's jq package): scalar
// results print raw, other values print as compact JSON.
package safejq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/itchyny/gojq"
)

// Limits bounds one evaluation. Zero fields select the defaults.
type Limits struct {
	// MaxSteps bounds gojq virtual machine instructions.
	MaxSteps int64
	// MaxWork bounds the cost of measuring values passed to native
	// functions, in visited nodes plus string bytes / 64.
	MaxWork int64
	// MaxMemory bounds the estimated bytes allocated, from instructions and
	// from values returned by native functions.
	MaxMemory int64
	// MaxValue bounds the expanded size in bytes of any value passed to or
	// returned by a native function, and of each output.
	MaxValue int64
	// MaxDepth bounds nesting.
	MaxDepth int
	// MaxOutput bounds the bytes written.
	MaxOutput int64
	// Timeout bounds wall-clock time.
	Timeout time.Duration
}

// DefaultLimits are generous for jq filters over GitHub API data while
// keeping a runaway expression to a fraction of a second and a few hundred
// megabytes at most.
var DefaultLimits = Limits{
	MaxSteps:  2_000_000,
	MaxWork:   50_000_000,
	MaxMemory: 192 << 20,
	MaxValue:  32 << 20,
	MaxDepth:  512,
	MaxOutput: 32 << 20,
	Timeout:   10 * time.Second,
}

func (l Limits) withDefaults() Limits {
	d := DefaultLimits
	if l.MaxSteps > 0 {
		d.MaxSteps = l.MaxSteps
	}
	if l.MaxWork > 0 {
		d.MaxWork = l.MaxWork
	}
	if l.MaxMemory > 0 {
		d.MaxMemory = l.MaxMemory
	}
	if l.MaxValue > 0 {
		d.MaxValue = l.MaxValue
	}
	if l.MaxDepth > 0 {
		d.MaxDepth = l.MaxDepth
	}
	if l.MaxOutput > 0 {
		d.MaxOutput = l.MaxOutput
	}
	if l.Timeout > 0 {
		d.Timeout = l.Timeout
	}
	return d
}

// Evaluate parses expr, runs it against input (a value decoded from JSON
// with encoding/json) and writes each result as gh --jq does.
func Evaluate(ctx context.Context, input any, expr string, w io.Writer, limits Limits) error {
	limits = limits.withDefaults()
	out := &limitedWriter{w: w, limit: limits.MaxOutput}
	return Run(ctx, input, expr, limits, func(m *Meter, v any) error {
		text, err := m.Format(v)
		if err != nil {
			return err
		}
		if _, err := io.WriteString(out, text+"\n"); err != nil {
			return err
		}
		return nil
	})
}

// Meter exposes the evaluation budget to output callbacks.
type Meter struct{ m *meter }

// Format renders a result as gh --jq does, after checking its size.
func (m *Meter) Format(v any) (string, error) {
	if text, ok := scalarString(v); ok {
		return text, nil
	}
	if _, err := m.m.measure(v); err != nil {
		return "", err
	}
	data, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// Run evaluates expr and calls emit for each result.
func Run(ctx context.Context, input any, expr string, limits Limits, emit func(*Meter, any) error) error {
	limits = limits.withDefaults()
	code, m, cancel, err := compile(ctx, expr, limits)
	if err != nil {
		return err
	}
	defer cancel()
	iter := code.RunWithContext(m, input)
	meterView := &Meter{m}
	for {
		v, ok := iter.Next()
		if !ok {
			break
		}
		if err, isErr := v.(error); isErr {
			if halt, ok := errors.AsType[*gojq.HaltError](err); ok && halt.Value() == nil {
				break
			}
			return m.translate(err)
		}
		if err := emit(meterView, v); err != nil {
			return m.translate(err)
		}
		if m.exceeded != nil {
			return m.exceeded
		}
	}
	if m.exceeded != nil {
		return m.exceeded
	}
	return m.translate(m.parent.Err())
}

// translate reports a deadline set by the limits as a limit error and keeps
// the caller's own cancellation.
func (m *meter) translate(err error) error {
	if err == nil {
		return nil
	}
	if m.exceeded != nil {
		return m.exceeded
	}
	if limit, ok := context.Cause(m.parent).(*LimitError); ok && errors.Is(err, context.DeadlineExceeded) {
		return limit
	}
	return err
}

func compile(ctx context.Context, expr string, limits Limits) (*gojq.Code, *meter, context.CancelFunc, error) {
	query, err := gojq.Parse(expr)
	if err != nil {
		return nil, nil, nil, parseError(expr, err)
	}
	if err := (&rewriter{}).query(query); err != nil {
		return nil, nil, nil, err
	}
	defs, err := prelude()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("jq sandbox: %w", err)
	}
	program := &gojq.Query{FuncDefs: defs, Term: &gojq.Term{Type: gojq.TermTypeQuery, Query: query}}
	timeoutErr := &LimitError{Kind: "time", Limit: int64(limits.Timeout / time.Millisecond)}
	parent, cancel := context.WithTimeoutCause(ctx, limits.Timeout, timeoutErr)
	m := &meter{parent: parent, limits: limits}
	code, err := gojq.Compile(program,
		// No environment, input iterator or module loader: env and $ENV are
		// empty, input is rejected at compile time and imports fail.
		gojq.WithEnvironLoader(func() []string { return nil }),
		gojq.WithFunction("_afs_pre", 1, 4, m.pre),
		gojq.WithFunction("_afs_post", 0, 0, m.post),
	)
	if err != nil {
		cancel()
		return nil, nil, nil, err
	}
	return code, m, cancel, nil
}

// parseError formats a parse error as go-gh does.
func parseError(expr string, err error) error {
	parseErr, ok := errors.AsType[*gojq.ParseError](err)
	if !ok {
		return err
	}
	str, line, column := lineColumn(expr, parseErr.Offset-len(parseErr.Token))
	return fmt.Errorf("failed to parse jq expression (line %d, column %d)\n    %s\n    %*c  %w", line, column, str, column, '^', err)
}

func lineColumn(expr string, offset int) (string, int, int) {
	for line := 1; ; line++ {
		index := strings.Index(expr, "\n")
		if index < 0 {
			return expr, line, offset + 1
		}
		if index >= offset {
			return expr[:index], line, offset + 1
		}
		expr = expr[index+1:]
		offset -= index + 1
	}
}

// scalarString mirrors go-gh's jsonScalarToString.
func scalarString(v any) (string, bool) {
	switch v := v.(type) {
	case string:
		return v, true
	case float64:
		if math.Trunc(v) == v {
			return strconv.FormatFloat(v, 'f', 0, 64), true
		}
		return strconv.FormatFloat(v, 'f', 2, 64), true
	case nil:
		return "", true
	case bool:
		return strconv.FormatBool(v), true
	}
	return "", false
}

type limitedWriter struct {
	w       io.Writer
	limit   int64
	written int64
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if w.written+int64(len(p)) > w.limit {
		return 0, &LimitError{Kind: "output", Limit: w.limit}
	}
	n, err := w.w.Write(p)
	w.written += int64(n)
	return n, err
}

// operators are the guarded functions whose input (.) is unused.
var operators = map[string]bool{
	"_add": true, "_subtract": true, "_multiply": true, "_divide": true, "_modulo": true,
	"_equal": true, "_notequal": true, "_greater": true, "_less": true, "_greatereq": true, "_lesseq": true,
}

// pre measures the input and arguments of a native call and applies the
// checks for natives whose result can be much larger than their inputs.
func (m *meter) pre(v any, args []any) any {
	name, _ := args[0].(string)
	values := args[1:]
	var in size
	if !operators[name] {
		var err error
		if in, err = m.measure(v); err != nil {
			return err
		}
	}
	sizes := make([]size, len(values))
	for i, arg := range values {
		var err error
		if sizes[i], err = m.measure(arg); err != nil {
			return err
		}
	}
	if err := m.check(name, v, in, values, sizes); err != nil {
		return err
	}
	return v
}

// post measures a native's result and charges it as allocated memory.
func (m *meter) post(v any, _ []any) any {
	s, err := m.measure(v)
	if err != nil {
		return err
	}
	if err := m.chargeMemory(s.bytes); err != nil {
		return err
	}
	return v
}

func (m *meter) tooLarge() error {
	return m.fail(&LimitError{Kind: "value", Limit: m.limits.MaxValue})
}

// check applies per-function bounds on the result size and work.
func (m *meter) check(name string, v any, in size, args []any, sizes []size) error {
	maxValue := float64(m.limits.MaxValue)
	switch name {
	case "_multiply":
		// String repetition: "x" * n.
		for _, order := range [2][2]int{{0, 1}, {1, 0}} {
			s, isString := args[order[0]].(string)
			n, isNumber := toFloat(args[order[1]])
			if isString && isNumber && n > 0 && float64(len(s))*math.Ceil(n) > maxValue {
				return m.tooLarge()
			}
		}
	case "setpath":
		path, _ := args[0].([]any)
		for _, key := range path {
			if n, ok := toFloat(key); ok && math.Abs(n)*nodeBytes > maxValue {
				return m.tooLarge()
			}
		}
	case "transpose":
		rows, _ := v.([]any)
		longest := 0
		for _, row := range rows {
			if r, ok := row.([]any); ok {
				longest = max(longest, len(r))
			}
		}
		if float64(len(rows))*float64(longest)*nodeBytes > maxValue {
			return m.tooLarge()
		}
	case "join":
		items, _ := v.([]any)
		sep, _ := args[0].(string)
		if float64(in.strings)+float64(len(items))*(float64(len(sep))+24) > maxValue {
			return m.tooLarge()
		}
	case "contains", "inside", "indices", "index", "rindex":
		a, aIsArray := v.([]any)
		b, bIsArray := args[0].([]any)
		if aIsArray && bIsArray {
			return m.chargeWork(int64(len(a)) * int64(len(b)))
		}
		if aIsArray {
			return m.chargeWork(int64(len(a)))
		}
		s, sIsString := v.(string)
		x, xIsString := args[0].(string)
		if name == "contains" || name == "inside" || !sIsString || !xIsString {
			break
		}
		// gojq explodes both strings into slices of boxed code points
		// before searching, and indices returns one boxed index per
		// match: bound both before the native allocates them.
		allocated := float64(len(s)+len(x)) * 24
		if name == "indices" {
			allocated += float64(len(s)) * 24
		}
		if allocated > maxValue {
			return m.tooLarge()
		}
		if err := m.chargeMemory(int64(allocated)); err != nil {
			return err
		}
		return m.chargeWork(int64(len(s)) * int64(max(len(x), 1)) / 8)
	case "_match":
		s, _ := v.(string)
		re, _ := args[0].(string)
		flags, _ := args[1].(string)
		if err := m.chargeWork(int64(len(s)) * int64(len(re)+1) / 8); err != nil {
			return err
		}
		if strings.Contains(flags, "g") {
			groups := strings.Count(re, "(") + 1
			if float64(len(s)+1)*float64(groups)*128 > maxValue {
				return m.tooLarge()
			}
		}
	case "tonumber":
		if s, ok := v.(string); ok && len(s) > 1000 {
			return errors.New("tonumber: input is too long")
		}
	case "fromjson":
		if s, ok := v.(string); ok {
			return m.checkJSONText(s)
		}
	case "tostring", "tojson", "format", "_tohtml", "_touri", "_tourid", "_tocsv",
		"_totsv", "_tosh", "_tobase64", "_tobase64d", "ascii_downcase", "ascii_upcase", "implode":
		if float64(in.strings)*6+float64(in.nodes)*48 > maxValue {
			return m.tooLarge()
		}
	case "explode", "split":
		if float64(in.strings)*24 > maxValue {
			return m.tooLarge()
		}
	case "strftime":
		if f, ok := args[0].(string); ok && float64(len(f))*64 > maxValue {
			return m.tooLarge()
		}
	case "sort", "_sort_by", "_group_by", "unique", "_unique_by", "_min_by", "_max_by", "min", "max":
		n := float64(in.nodes)
		return m.chargeWork(int64(n * math.Log2(n+2)))
	}
	return nil
}

// checkJSONText bounds number literals (which gojq parses into big
// integers) and nesting before fromjson parses s.
func (m *meter) checkJSONText(s string) error {
	run, depth := 0, 0
	inString, escaped := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inString {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		switch {
		case c == '"':
			inString = true
		case c == '[' || c == '{':
			depth++
			if depth > m.limits.MaxDepth {
				return m.fail(&LimitError{Kind: "depth", Limit: int64(m.limits.MaxDepth)})
			}
		case c == ']' || c == '}':
			depth--
		}
		if c >= '0' && c <= '9' {
			run++
			if run > 1000 {
				return errors.New("fromjson: number literal is too long")
			}
		} else {
			run = 0
		}
	}
	return nil
}

func toFloat(v any) (float64, bool) {
	switch v := v.(type) {
	case int:
		return float64(v), true
	case float64:
		return v, true
	case *big.Int:
		f, _ := new(big.Float).SetInt(v).Float64()
		return f, true
	}
	return 0, false
}
