package gh

// The --template function set ports go-gh's template package (MIT License,
// Copyright (c) 2021 GitHub Inc., github.com/cli/go-gh v2.17.1) with these
// differences for the sandbox: color and autocolor never emit escape codes,
// hyperlink prints only its text, call is refused, printf rejects large
// widths, output is bounded, every range iteration and template call
// counts against a step budget that also observes cancellation, and the
// strings and table rows that functions build count against a memory
// budget before they are allocated.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"text/template"
	"text/template/parse"
	"time"
)

const (
	maxTemplateSource = 64 << 10
	maxTemplateSteps  = 2_000_000
	maxPrintfWidth    = 1024
	maxTableCells     = 1 << 20
	templateWidth     = 80 // gh's width when stdout is not a terminal
	tickFunction      = "_afs_tick"
)

var (
	errTemplateSteps  = fmt.Errorf("template exceeded the limit of %d steps", maxTemplateSteps)
	errTemplateMemory = errors.New("template exceeded its memory limit")
	errTemplateTable  = fmt.Errorf("template table exceeded the limit of %d cells", maxTableCells)
)

type templateState struct {
	ctx   context.Context
	steps int
	table alignedTable
	out   *cappedWriter
	now   time.Time
	// allocated counts the bytes of every value template functions have
	// built, which allocLimit bounds. No single value may exceed the output
	// limit.
	allocated  int64
	allocLimit int64
	// tableBytes and tableCells count what tablerow has buffered.
	tableBytes int64
	tableCells int64
}

// reserve admits a value of up to n bytes, before it is built.
func (s *templateState) reserve(n int64) error {
	if n > s.out.limit || s.allocated+n > s.allocLimit {
		return fmt.Errorf("%w of %d bytes", errTemplateMemory, s.allocLimit)
	}
	return nil
}

// charge records a value of n bytes that a function built.
func (s *templateState) charge(n int64) error {
	s.allocated += n
	if s.allocated > s.allocLimit {
		return fmt.Errorf("%w of %d bytes", errTemplateMemory, s.allocLimit)
	}
	return nil
}

func (s *templateState) tick() (string, error) {
	s.steps++
	if s.steps > maxTemplateSteps {
		return "", errTemplateSteps
	}
	if s.steps%1024 == 0 {
		if err := s.ctx.Err(); err != nil {
			return "", err
		}
	}
	return "", nil
}

func executeTemplate(ctx context.Context, w io.Writer, source string, data any, inv *Invocation) error {
	if len(source) > maxTemplateSource {
		return fmt.Errorf("template is longer than %d bytes", maxTemplateSource)
	}
	limit := inv.Config.MaxTemplateOutput
	if limit <= 0 {
		limit = 16 << 20
	}
	state := &templateState{ctx: ctx, out: &cappedWriter{w: w, limit: limit}, now: inv.Now(), allocLimit: 4 * limit}
	state.table.maxWidth = templateWidth
	tmpl, err := template.New("").Funcs(templateFuncs(state)).Parse(source)
	if err != nil {
		return err
	}
	if err := checkTemplateCycles(tmpl); err != nil {
		return err
	}
	for _, t := range tmpl.Templates() {
		if t.Tree != nil && t.Tree.Root != nil {
			instrument(t.Tree, t.Tree.Root)
			t.Tree.Root.Nodes = append([]parse.Node{tickNode(t.Tree, t.Tree.Root.Pos)}, t.Tree.Root.Nodes...)
		}
	}
	if err := tmpl.Execute(state.out, data); err != nil {
		return unwrapTemplateLimit(err, state)
	}
	return state.table.render(state.out)
}

// unwrapTemplateLimit reports a limit without text/template's position
// prefix.
func unwrapTemplateLimit(err error, s *templateState) error {
	switch {
	case errors.Is(err, errTemplateSteps):
		return errTemplateSteps
	case errors.Is(err, errTemplateTable):
		return errTemplateTable
	case errors.Is(err, errTemplateMemory):
		return fmt.Errorf("%w of %d bytes", errTemplateMemory, s.allocLimit)
	case errors.Is(err, errTemplateOutput):
		return fmt.Errorf("%w of %d bytes", errTemplateOutput, s.out.limit)
	}
	return err
}

// instrument adds a step to the start of every range body.
func instrument(tree *parse.Tree, list *parse.ListNode) {
	if list == nil {
		return
	}
	for _, n := range list.Nodes {
		switch n := n.(type) {
		case *parse.RangeNode:
			n.List.Nodes = append([]parse.Node{tickNode(tree, n.Pos)}, n.List.Nodes...)
			instrument(tree, n.List)
			instrument(tree, n.ElseList)
		case *parse.IfNode:
			instrument(tree, n.List)
			instrument(tree, n.ElseList)
		case *parse.WithNode:
			instrument(tree, n.List)
			instrument(tree, n.ElseList)
		case *parse.ListNode:
			instrument(tree, n)
		}
	}
}

// checkTemplateCycles rejects recursive {{template}} calls, which could
// otherwise nest up to text/template's depth limit of 100000 frames.
func checkTemplateCycles(tmpl *template.Template) error {
	calls := map[string][]string{}
	for _, t := range tmpl.Templates() {
		if t.Tree != nil {
			calls[t.Name()] = templateCalls(t.Tree.Root, nil)
		}
	}
	state := map[string]int{}
	var visit func(name string) error
	visit = func(name string) error {
		switch state[name] {
		case 1:
			return fmt.Errorf("template %q calls itself; recursive templates are not supported", name)
		case 2:
			return nil
		}
		state[name] = 1
		for _, callee := range calls[name] {
			if err := visit(callee); err != nil {
				return err
			}
		}
		state[name] = 2
		return nil
	}
	for name := range calls {
		if err := visit(name); err != nil {
			return err
		}
	}
	return nil
}

func templateCalls(n parse.Node, out []string) []string {
	switch n := n.(type) {
	case *parse.ListNode:
		if n != nil {
			for _, c := range n.Nodes {
				out = templateCalls(c, out)
			}
		}
	case *parse.TemplateNode:
		out = append(out, n.Name)
	case *parse.RangeNode:
		out = templateCalls(n.List, templateCalls(n.ElseList, out))
	case *parse.IfNode:
		out = templateCalls(n.List, templateCalls(n.ElseList, out))
	case *parse.WithNode:
		out = templateCalls(n.List, templateCalls(n.ElseList, out))
	}
	return out
}

func tickNode(tree *parse.Tree, pos parse.Pos) parse.Node {
	ident := parse.NewIdentifier(tickFunction).SetTree(tree).SetPos(pos)
	cmd := &parse.CommandNode{NodeType: parse.NodeCommand, Pos: pos, Args: []parse.Node{ident}}
	pipe := &parse.PipeNode{NodeType: parse.NodePipe, Pos: pos, Cmds: []*parse.CommandNode{cmd}}
	return &parse.ActionNode{NodeType: parse.NodeAction, Pos: pos, Pipe: pipe}
}

var errTemplateOutput = errors.New("template output exceeded its limit")

type cappedWriter struct {
	w       io.Writer
	limit   int64
	written int64
}

func (c *cappedWriter) Write(p []byte) (int, error) {
	if c.written+int64(len(p)) > c.limit {
		return 0, fmt.Errorf("%w of %d bytes", errTemplateOutput, c.limit)
	}
	n, err := c.w.Write(p)
	c.written += int64(n)
	return n, err
}

func templateFuncs(s *templateState) template.FuncMap {
	colorFunc := func(_ string, input any) (string, error) { return jsonScalarToString(input) }
	return template.FuncMap{
		tickFunction: s.tick,
		"autocolor":  colorFunc,
		"color":      colorFunc,
		"hyperlink": func(link, text string) string {
			if text == "" {
				return link
			}
			return text
		},
		"join": func(sep string, input []any) (string, error) {
			parts := make([]string, 0, len(input))
			size := 0
			for _, item := range input {
				text, err := jsonScalarToString(item)
				if err != nil {
					return "", err
				}
				size += len(text) + len(sep) + 16
				if err := s.reserve(int64(size)); err != nil {
					return "", err
				}
				parts = append(parts, text)
			}
			return s.built(strings.Join(parts, sep))
		},
		"pluck": func(field string, input []any) ([]any, error) {
			if err := s.charge(int64(len(input)) * 16); err != nil {
				return nil, err
			}
			var results []any
			for _, item := range input {
				obj, ok := item.(map[string]any)
				if !ok {
					return nil, fmt.Errorf("pluck: expected objects, got %T", item)
				}
				results = append(results, obj[field])
			}
			return results, nil
		},
		"tablerow": func(fields ...any) (string, error) {
			row := make([]string, 0, len(fields))
			for _, f := range fields {
				text, err := jsonScalarToString(f)
				if err != nil {
					return "", fmt.Errorf("failed to write table row: %v", err)
				}
				row = append(row, text)
			}
			if err := s.addTableRow(row); err != nil {
				return "", err
			}
			return "", nil
		},
		"tablerender": func() (string, error) {
			err := s.table.render(s.out)
			s.tableBytes, s.tableCells = 0, 0
			if err != nil {
				return "", fmt.Errorf("failed to render table: %w", err)
			}
			return "", nil
		},
		"timeago": func(input string) (string, error) {
			t, err := time.Parse(time.RFC3339, input)
			if err != nil {
				return "", err
			}
			return timeAgo(s.now.Sub(t)), nil
		},
		"timefmt": func(format, input string) (string, error) {
			if len(format) > maxPrintfWidth {
				return "", errors.New("timefmt: format is too long")
			}
			t, err := time.Parse(time.RFC3339, input)
			if err != nil {
				return "", err
			}
			return t.Format(format), nil
		},
		"truncate": func(maxWidth int, v any) (string, error) {
			if v == nil {
				return "", nil
			}
			if str, ok := v.(string); ok {
				return truncateDisplay(maxWidth, str), nil
			}
			return "", fmt.Errorf("invalid value; expected string, got %T", v)
		},
		// The sprig functions gh exposes, with sprig's argument order.
		"contains":  func(substr, str string) bool { return strings.Contains(str, substr) },
		"hasPrefix": func(prefix, str string) bool { return strings.HasPrefix(str, prefix) },
		"hasSuffix": func(suffix, str string) bool { return strings.HasSuffix(str, suffix) },
		"regexMatch": func(re, str string) (bool, error) {
			if len(re) > maxPrintfWidth {
				return false, errors.New("regexMatch: expression is too long")
			}
			return regexp.MatchString(re, str)
		},
		"replace": func(old, replacement, src string) (string, error) {
			n := strings.Count(src, old)
			if old == "" {
				n = len(src) + 1
			}
			size := float64(len(src)) + float64(n)*float64(len(replacement))
			if size > float64(s.out.limit) {
				return "", fmt.Errorf("%w of %d bytes", errTemplateOutput, s.out.limit)
			}
			if err := s.reserve(int64(size)); err != nil {
				return "", err
			}
			return s.built(strings.ReplaceAll(src, old, replacement))
		},
		// Builtins overridden for the sandbox: each bounds the string it
		// builds before building it.
		"call": func(...any) (string, error) { return "", errors.New("call is not supported in templates") },
		"printf": func(format string, args ...any) (string, error) {
			f, err := checkFormat(format)
			if err != nil {
				return "", err
			}
			if err := s.reserve(f.estimate(s.out.limit, args)); err != nil {
				return "", err
			}
			return s.built(fmt.Sprintf(format, args...))
		},
		"print": func(args ...any) (string, error) {
			if err := s.reserve(printEstimate(s.out.limit, args)); err != nil {
				return "", err
			}
			return s.built(fmt.Sprint(args...))
		},
		"println": func(args ...any) (string, error) {
			if err := s.reserve(printEstimate(s.out.limit, args)); err != nil {
				return "", err
			}
			return s.built(fmt.Sprintln(args...))
		},
		"html":     s.escaper(template.HTMLEscaper),
		"js":       s.escaper(template.JSEscaper),
		"urlquery": s.escaper(template.URLQueryEscaper),
	}
}

// built charges a string a function has built.
func (s *templateState) built(v string) (string, error) {
	if err := s.charge(int64(len(v))); err != nil {
		return "", err
	}
	return v, nil
}

// escaper bounds an escaping builtin, whose output is at most six bytes
// for each byte of its formatted arguments.
func (s *templateState) escaper(escape func(...any) string) func(...any) (string, error) {
	return func(args ...any) (string, error) {
		budget := s.out.limit / 6
		if n := printEstimate(budget, args); n > budget {
			return "", fmt.Errorf("%w of %d bytes", errTemplateMemory, s.allocLimit)
		} else if err := s.reserve(n * 6); err != nil {
			return "", err
		}
		return s.built(escape(args...))
	}
}

// addTableRow buffers a tablerow row, counting its rendered size against
// the output limit and its cells against the cell limit.
func (s *templateState) addTableRow(row []string) error {
	s.tableCells += int64(len(row)) + 1
	if s.tableCells > maxTableCells {
		return errTemplateTable
	}
	size := int64(1)
	for _, cell := range row {
		size += int64(len(cell)) + 2
	}
	s.tableBytes += size
	if s.out.written+s.tableBytes > s.out.limit {
		return fmt.Errorf("%w of %d bytes", errTemplateOutput, s.out.limit)
	}
	if err := s.charge(size + int64(len(row))*16); err != nil {
		return err
	}
	s.table.addRow(row)
	return nil
}

// printfFormat describes a printf format for estimating its output.
type printfFormat struct {
	length int
	verbs  int
	// pad is the largest width or precision, added to every formatted
	// value because fmt applies it to each element of a slice or map.
	pad int64
	// expand multiplies string lengths: quoting and hex can grow a byte
	// into several.
	expand int64
	// fixed is set by %f and %F, which print every digit of a float.
	fixed bool
}

// checkFormat rejects printf verbs with widths or precisions that would
// allocate large strings, and '*' widths taken from arguments.
func checkFormat(format string) (printfFormat, error) {
	f := printfFormat{length: len(format), expand: 1}
	if len(format) > maxTemplateSource {
		return f, errors.New("printf: format is too long")
	}
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			continue
		}
		for i++; i < len(format); i++ {
			c := format[i]
			if c == '*' {
				return f, errors.New("printf: '*' widths are not supported in templates")
			}
			if c >= '0' && c <= '9' {
				j := i
				for j < len(format) && format[j] >= '0' && format[j] <= '9' {
					j++
				}
				n, err := strconv.Atoi(format[i:j])
				if err != nil || n > maxPrintfWidth {
					return f, fmt.Errorf("printf: widths and precisions above %d are not supported", maxPrintfWidth)
				}
				f.pad = max(f.pad, int64(n))
				i = j - 1
				continue
			}
			if strings.IndexByte("+-# .[]", c) >= 0 {
				continue
			}
			f.verbs++
			switch c {
			case 'q', 'x', 'X', 'U', 'b', 'o', 'O':
				f.expand = 6
			case 'f', 'F':
				f.fixed = true
			}
			break
		}
	}
	return f, nil
}

// estimate bounds the length of fmt.Sprintf(format, args...), stopping
// once it exceeds limit.
func (f printfFormat) estimate(limit int64, args []any) int64 {
	numberSize := int64(32)
	if f.fixed {
		numberSize = 330 // %f of the largest float64
	}
	e := formatEstimator{limit: limit, pad: f.pad, expand: f.expand, number: numberSize}
	e.n = int64(f.length) + int64(f.verbs)*32
	for _, arg := range args {
		e.n += 32 // %!verb(type=...) and %!(EXTRA ...) decorations
		e.add(reflect.ValueOf(arg), 0)
	}
	return e.n
}

// printEstimate bounds the length of fmt.Sprint(args...) and
// fmt.Sprintln(args...), stopping once it exceeds limit.
func printEstimate(limit int64, args []any) int64 {
	e := formatEstimator{limit: limit, expand: 1, number: 32}
	for _, arg := range args {
		e.n++ // separator
		e.add(reflect.ValueOf(arg), 0)
	}
	return e.n + 1
}

// formatEstimator bounds how many bytes fmt writes for a value.
type formatEstimator struct {
	limit, n, pad, expand, number int64
}

func (e *formatEstimator) add(v reflect.Value, depth int) {
	if e.n > e.limit {
		return
	}
	if depth > 100 {
		e.n = e.limit + 1
		return
	}
	e.n += e.pad
	switch v.Kind() {
	case reflect.Invalid:
		e.n += 16
	case reflect.Interface, reflect.Pointer:
		if v.IsNil() {
			e.n += 16
			return
		}
		e.n += 2
		e.add(v.Elem(), depth+1)
	case reflect.String:
		e.n += int64(v.Len()) * e.expand
	case reflect.Slice, reflect.Array:
		e.n += 2
		for i := range v.Len() {
			if e.n > e.limit {
				return
			}
			e.n++
			e.add(v.Index(i), depth+1)
		}
	case reflect.Map:
		e.n += 5
		for it := v.MapRange(); it.Next(); {
			if e.n > e.limit {
				return
			}
			e.n += 2
			e.add(it.Key(), depth+1)
			e.add(it.Value(), depth+1)
		}
	case reflect.Struct:
		e.n += 2
		for i := range v.NumField() {
			e.n += int64(len(v.Type().Field(i).Name)) + 2
			e.add(v.Field(i), depth+1)
		}
	case reflect.Complex64, reflect.Complex128:
		e.n += 2*e.number*e.expand + 4
	default:
		e.n += e.number * e.expand
	}
}

func jsonScalarToString(input any) (string, error) {
	switch v := input.(type) {
	case string:
		return v, nil
	case float64:
		if math.Trunc(v) == v {
			return strconv.FormatFloat(v, 'f', 0, 64), nil
		}
		return strconv.FormatFloat(v, 'f', 2, 64), nil
	case nil:
		return "", nil
	case bool:
		return strconv.FormatBool(v), nil
	}
	return "", fmt.Errorf("cannot convert type to string: %v", input)
}

func timeAgo(ago time.Duration) string {
	switch {
	case ago < time.Minute:
		return "just now"
	case ago < time.Hour:
		return Pluralize(int(ago.Minutes()), "minute") + " ago"
	case ago < 24*time.Hour:
		return Pluralize(int(ago.Hours()), "hour") + " ago"
	case ago < 30*24*time.Hour:
		return Pluralize(int(ago.Hours())/24, "day") + " ago"
	case ago < 365*24*time.Hour:
		return Pluralize(int(ago.Hours())/24/30, "month") + " ago"
	}
	return Pluralize(int(ago.Hours()/24/365), "year") + " ago"
}
