package gh

// The --template function set ports go-gh's template package (MIT License,
// Copyright (c) 2021 GitHub Inc., github.com/cli/go-gh v2.17.1) with these
// differences for the sandbox: color and autocolor never emit escape codes,
// hyperlink prints only its text, call is refused, printf rejects large
// widths, output is bounded, and every range iteration and template call
// counts against a step budget that also observes cancellation.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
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
	templateWidth     = 80 // gh's width when stdout is not a terminal
	tickFunction      = "_afs_tick"
)

var errTemplateSteps = fmt.Errorf("template exceeded the limit of %d steps", maxTemplateSteps)

type templateState struct {
	ctx   context.Context
	steps int
	table alignedTable
	out   *cappedWriter
	now   time.Time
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
	state := &templateState{ctx: ctx, out: &cappedWriter{w: w, limit: limit}, now: inv.Now()}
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
		if errors.Is(err, errTemplateSteps) || errors.Is(err, errTemplateOutput) {
			return unwrapTemplateLimit(err)
		}
		return err
	}
	return state.table.render(state.out)
}

func unwrapTemplateLimit(err error) error {
	if errors.Is(err, errTemplateSteps) {
		return errTemplateSteps
	}
	return errTemplateOutput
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
				size += len(text) + len(sep)
				if int64(size) > s.out.limit {
					return "", errTemplateOutput
				}
				parts = append(parts, text)
			}
			return strings.Join(parts, sep), nil
		},
		"pluck": func(field string, input []any) ([]any, error) {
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
			s.table.addRow(row)
			return "", nil
		},
		"tablerender": func() (string, error) {
			if err := s.table.render(s.out); err != nil {
				return "", fmt.Errorf("failed to render table: %v", err)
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
			if float64(len(src))+float64(n)*float64(len(replacement)) > float64(s.out.limit) {
				return "", errTemplateOutput
			}
			return strings.ReplaceAll(src, old, replacement), nil
		},
		// Builtins overridden for the sandbox.
		"call": func(...any) (string, error) { return "", errors.New("call is not supported in templates") },
		"printf": func(format string, args ...any) (string, error) {
			if err := checkFormat(format); err != nil {
				return "", err
			}
			return fmt.Sprintf(format, args...), nil
		},
	}
}

// checkFormat rejects printf verbs with widths or precisions that would
// allocate large strings, and '*' widths taken from arguments.
func checkFormat(format string) error {
	if len(format) > maxTemplateSource {
		return errors.New("printf: format is too long")
	}
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			continue
		}
		for i++; i < len(format); i++ {
			c := format[i]
			if c == '*' {
				return errors.New("printf: '*' widths are not supported in templates")
			}
			if c >= '0' && c <= '9' {
				j := i
				for j < len(format) && format[j] >= '0' && format[j] <= '9' {
					j++
				}
				if n, err := strconv.Atoi(format[i:j]); err != nil || n > maxPrintfWidth {
					return fmt.Errorf("printf: widths and precisions above %d are not supported", maxPrintfWidth)
				}
				i = j - 1
				continue
			}
			if strings.IndexByte("+-# .[]", c) >= 0 {
				continue
			}
			break
		}
	}
	return nil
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
