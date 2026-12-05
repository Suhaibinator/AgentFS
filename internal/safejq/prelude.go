package safejq

import (
	_ "embed"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/itchyny/gojq"
)

// The sandbox relies on three properties of gojq's compiler:
//
//  1. A call by name (including the calls gojq generates for string
//     interpolation, @formats, update-assignment operators and "..")
//     resolves to definitions in the query's own scopes before builtins.
//     The prelude therefore shadows every costly native function with a
//     definition that measures its arguments first.
//  2. Arithmetic and comparison operators, and "=", compile to direct
//     native calls that bypass name resolution. The rewriter turns them
//     into calls by name (`a + b` becomes `_add(a; b)`), which gojq
//     evaluates in the same order.
//  3. gojq's own jq-defined builtins are compiled in an isolated scope and
//     would call natives directly, so the prelude carries rewritten copies of
//     them (builtin.jq) that the query's calls resolve to instead.

//go:embed builtin.jq
var builtinSource string

// operatorFuncs maps operators to the internal function names gojq uses.
var operatorFuncs = map[gojq.Operator]string{
	gojq.OpAdd: "_add", gojq.OpSub: "_subtract", gojq.OpMul: "_multiply",
	gojq.OpDiv: "_divide", gojq.OpMod: "_modulo",
	gojq.OpEq: "_equal", gojq.OpNe: "_notequal", gojq.OpGt: "_greater",
	gojq.OpLt: "_less", gojq.OpGe: "_greatereq", gojq.OpLe: "_lesseq",
	gojq.OpAssign: "_assign",
}

// wrappedNatives lists native functions (name/arity) whose cost depends on
// the size of their input or arguments. Each is shadowed by a guard.
var wrappedNatives = []string{
	"_add/2", "_subtract/2", "_multiply/2", "_divide/2", "_modulo/2",
	"_equal/2", "_notequal/2", "_greater/2", "_less/2", "_greatereq/2", "_lesseq/2",
	"add/0", "keys/0", "tonumber/0", "tostring/0", "toboolean/0", "reverse/0",
	"contains/1", "inside/1", "indices/1", "index/1", "rindex/1",
	"startswith/1", "endswith/1", "ltrimstr/1", "rtrimstr/1", "trimstr/1",
	"ltrim/0", "rtrim/0", "trim/0", "explode/0", "implode/0", "split/1", "join/1",
	"ascii_downcase/0", "ascii_upcase/0", "tojson/0", "fromjson/0", "format/1",
	"_tohtml/0", "_touri/0", "_tourid/0", "_tocsv/0", "_totsv/0", "_tosh/0",
	"_tobase64/0", "_tobase64d/0",
	"flatten/0", "flatten/1", "min/0", "max/0", "_min_by/1", "_max_by/1",
	"sort/0", "_sort_by/1", "_group_by/1", "unique/0", "_unique_by/1",
	"setpath/2", "delpaths/1", "transpose/0", "bsearch/1",
	"gmtime/0", "mktime/0", "strftime/1", "strptime/1",
	"_match/3", "_captures/0", "error/0", "error/1", "halt_error/0", "halt_error/1",
}

// safeNatives are natives whose cost is constant or bounded by the length of
// one input without allocation, or that only gojq's compiler reaches. They
// remain unwrapped, which also keeps path expressions (getpath, empty,
// indexing) working.
var safeNatives = []string{
	"empty/0", "path/1", "env/0", "builtins/0", "length/0", "utf8bytelength/0",
	"type/0", "has/1", "getpath/1", "now/0", "halt/0", "infinite/0", "nan/0",
	"isinfinite/0", "isfinite/0", "isnan/0", "isnormal/0", "_range/3", "_alternative/2",
	"_negate/0", "_plus/0", "_last/1", "_index/2", "_slice/3",
	// Math functions take and return numbers.
	"acos/0", "acosh/0", "asin/0", "asinh/0", "atan/0", "atan2/2", "atanh/0",
	"cbrt/0", "ceil/0", "copysign/2", "cos/0", "cosh/0", "drem/2", "erf/0",
	"erfc/0", "exp/0", "exp10/0", "exp2/0", "expm1/0", "fabs/0", "fdim/2",
	"floor/0", "fma/3", "fmax/2", "fmin/2", "fmod/2", "frexp/0", "gamma/0",
	"hypot/2", "j0/0", "j1/0", "jn/2", "ldexp/2", "lgamma/0", "log/0",
	"log10/0", "log1p/0", "log2/0", "logb/0", "modf/0", "nearbyint/0",
	"nextafter/2", "nexttoward/2", "pow/2", "remainder/2", "rint/0", "round/0",
	"scalb/2", "scalbln/2", "significand/0", "sin/0", "sinh/0", "sqrt/0",
	"tan/0", "tanh/0", "tgamma/0", "trunc/0", "y0/0", "y1/0", "yn/2",
}

// rejected names are unavailable: they read process input, write to the
// host's standard error, load modules or depend on the host time zone.
var rejected = map[string]string{
	"input":             "reads additional inputs",
	"inputs":            "reads additional inputs",
	"debug":             "writes to standard error",
	"stderr":            "writes to standard error",
	"input_filename":    "reads input file names",
	"input_line_number": "reads input positions",
	"modulemeta":        "loads modules",
	"get_search_list":   "reads module search paths",
	"localtime":         "depends on the host time zone",
	"strflocaltime":     "depends on the host time zone",
	"$__prog_args":      "reads program arguments",
}

// The prelude replaces gojq's specially compiled assignment builtins, which
// call setpath and delpaths directly. _modify keeps gojq's semantics: an
// update that produces no value deletes the path after all updates.
const assignmentSource = `
def _assign(p; $x): reduce path(p) as $q (.; setpath($q; $x));
def _modify(p; f):
  reduce path(p) as $q ([., []];
    . as [$v, $d] |
    [first($v | getpath($q) | f)] as $ys |
    if $ys == [] then [$v, $d + [$q]] else [($v | setpath($q; $ys[0])), $d] end)
  | . as [$v, $d] | $v | delpaths($d);
`

func wrapperSource() string {
	var b strings.Builder
	for _, spec := range wrappedNatives {
		name, arity := splitSpec(spec)
		params := make([]string, arity)
		vars := make([]string, arity)
		for i := range arity {
			params[i] = fmt.Sprintf("a%d", i)
			vars[i] = fmt.Sprintf("$a%d", i)
		}
		guard := "_afs_w_" + name
		head, call, bind := guard, name, ""
		if arity > 0 {
			head = guard + "(" + strings.Join(params, "; ") + ")"
			call = name + "(" + strings.Join(vars, "; ") + ")"
			for i := arity - 1; i >= 0; i-- {
				bind += fmt.Sprintf("a%d as $a%d | ", i, i)
			}
		}
		pre := fmt.Sprintf("_afs_pre(%q)", name)
		if arity > 0 {
			pre = fmt.Sprintf("_afs_pre(%q; %s)", name, strings.Join(vars, "; "))
		}
		// Native arguments are evaluated last to first; binding them in
		// that order preserves the order of multiple outputs.
		fmt.Fprintf(&b, "def %s: %s%s | %s | _afs_post;\n", head, bind, pre, call)
		if arity > 0 {
			fmt.Fprintf(&b, "def %s(%s): %s(%s);\n", name, strings.Join(params, "; "), guard, strings.Join(params, "; "))
		} else {
			fmt.Fprintf(&b, "def %s: %s;\n", name, guard)
		}
	}
	return b.String()
}

func splitSpec(spec string) (string, int) {
	name, arity, _ := strings.Cut(spec, "/")
	n := 0
	fmt.Sscan(arity, &n)
	return name, n
}

var (
	preludeOnce sync.Once
	preludeDefs []*gojq.FuncDef
	preludeErr  error
)

// prelude parses and rewrites the guard definitions once. gojq does not
// modify a query while compiling it, so the definitions are shared.
func prelude() ([]*gojq.FuncDef, error) {
	preludeOnce.Do(func() {
		preludeDefs, preludeErr = buildPrelude()
	})
	return preludeDefs, preludeErr
}

func buildPrelude() ([]*gojq.FuncDef, error) {
	wrappers, err := gojq.Parse(wrapperSource() + ".")
	if err != nil {
		return nil, fmt.Errorf("guard definitions: %w", err)
	}
	assignments, err := gojq.Parse(assignmentSource + ".")
	if err != nil {
		return nil, fmt.Errorf("assignment definitions: %w", err)
	}
	builtins, err := gojq.Parse(builtinSource + ".")
	if err != nil {
		return nil, fmt.Errorf("builtin definitions: %w", err)
	}
	var defs []*gojq.FuncDef
	for _, def := range builtins.FuncDefs {
		if _, ok := rejected[def.Name]; ok {
			continue
		}
		defs = append(defs, def)
	}
	defs = dependencyOrder(defs)
	rewriter := &rewriter{trusted: true}
	for _, def := range append(slices.Clone(assignments.FuncDefs), defs...) {
		if err := rewriter.query(def.Body); err != nil {
			return nil, fmt.Errorf("builtin %s/%d: %w", def.Name, len(def.Args), err)
		}
	}
	// Guards first, so the native calls inside them resolve to gojq's
	// natives; then the assignment builtins and gojq's jq definitions, whose
	// calls resolve to the guards.
	return slices.Concat(wrappers.FuncDefs, assignments.FuncDefs, defs), nil
}

func defKey(name string, arity int) string { return fmt.Sprintf("%s/%d", name, arity) }

// dependencyOrder sorts definitions so that each comes after the
// definitions it calls, because a jq definition only sees earlier ones.
func dependencyOrder(defs []*gojq.FuncDef) []*gojq.FuncDef {
	byKey := make(map[string]*gojq.FuncDef, len(defs))
	for _, def := range defs {
		byKey[defKey(def.Name, len(def.Args))] = def
	}
	state := map[string]int{}
	var ordered []*gojq.FuncDef
	var visit func(def *gojq.FuncDef)
	visit = func(def *gojq.FuncDef) {
		key := defKey(def.Name, len(def.Args))
		if state[key] != 0 {
			return
		}
		state[key] = 1
		for _, call := range calledFunctions(def) {
			if dep := byKey[call]; dep != nil && dep != def {
				visit(dep)
			}
		}
		state[key] = 2
		ordered = append(ordered, def)
	}
	for _, def := range defs {
		visit(def)
	}
	return ordered
}

// calledFunctions lists the name/arity of calls in a definition, excluding
// its parameters. It over-approximates (ignoring local definitions), which
// only affects ordering.
func calledFunctions(def *gojq.FuncDef) []string {
	params := map[string]bool{}
	for _, p := range def.Args {
		params[strings.TrimPrefix(p, "$")] = true
	}
	var calls []string
	visitFuncs(def.Body, func(f *gojq.Func) {
		if !(len(f.Args) == 0 && params[f.Name]) {
			calls = append(calls, defKey(f.Name, len(f.Args)))
		}
	})
	return calls
}

// visitFuncs calls fn for every function call in q, including the calls
// that operators become after rewriting.
func visitFuncs(q *gojq.Query, fn func(*gojq.Func)) {
	(&rewriter{trusted: true, visit: fn}).walkOnly(q)
}

// rewriter turns operators into calls by name and validates names. In
// trusted mode (the prelude) internal names are allowed.
type rewriter struct {
	trusted bool
	visit   func(*gojq.Func)
	dryRun  bool
}

func (r *rewriter) walkOnly(q *gojq.Query) {
	r.dryRun = true
	_ = r.query(q)
}

func (r *rewriter) query(q *gojq.Query) error {
	if q == nil {
		return nil
	}
	if len(q.Imports) > 0 || q.Meta != nil {
		return fmt.Errorf("jq modules (import, include and module directives) are not supported")
	}
	for _, def := range q.FuncDefs {
		if err := r.definition(def); err != nil {
			return err
		}
	}
	if err := r.term(q.Term); err != nil {
		return err
	}
	for _, p := range q.Patterns {
		if err := r.pattern(p); err != nil {
			return err
		}
	}
	if err := r.query(q.Left); err != nil {
		return err
	}
	if err := r.query(q.Right); err != nil {
		return err
	}
	if name, ok := operatorFuncs[q.Op]; ok {
		call := &gojq.Func{Name: name, Args: []*gojq.Query{q.Left, q.Right}}
		if r.visit != nil {
			r.visit(call)
		}
		if !r.dryRun {
			q.Term = &gojq.Term{Type: gojq.TermTypeFunc, Func: call}
			q.Left, q.Right, q.Op = nil, nil, 0
		}
	}
	return nil
}

func (r *rewriter) definition(def *gojq.FuncDef) error {
	if !r.trusted {
		if err := checkUserName(def.Name, true); err != nil {
			return err
		}
		for _, arg := range def.Args {
			if err := checkUserName(arg, false); err != nil {
				return err
			}
		}
	}
	return r.query(def.Body)
}

// reservedDefinitions are internal names a user may not redefine, because
// the rewritten operators resolve to them.
var reservedDefinitions = map[string]bool{
	"_add": true, "_subtract": true, "_multiply": true, "_divide": true, "_modulo": true,
	"_equal": true, "_notequal": true, "_greater": true, "_less": true, "_greatereq": true,
	"_lesseq": true, "_assign": true, "_modify": true, "_alternative": true,
}

func checkUserName(name string, definition bool) error {
	bare := strings.TrimPrefix(name, "$")
	if strings.HasPrefix(bare, "_afs") || strings.HasPrefix(bare, "__afs") || (definition && reservedDefinitions[name]) {
		return fmt.Errorf("jq name %s is reserved", name)
	}
	return nil
}

func (r *rewriter) function(f *gojq.Func) error {
	if !r.trusted {
		if reason, ok := rejected[f.Name]; ok {
			return fmt.Errorf("jq function %s is not supported because it %s", f.Name, reason)
		}
		if err := checkUserName(f.Name, false); err != nil {
			return err
		}
	}
	if r.visit != nil {
		r.visit(f)
	}
	for _, arg := range f.Args {
		if err := r.query(arg); err != nil {
			return err
		}
	}
	return nil
}

func (r *rewriter) term(t *gojq.Term) error {
	if t == nil {
		return nil
	}
	var queries []*gojq.Query
	switch t.Type {
	case gojq.TermTypeIndex:
		if err := r.index(t.Index); err != nil {
			return err
		}
	case gojq.TermTypeFunc:
		if err := r.function(t.Func); err != nil {
			return err
		}
	case gojq.TermTypeObject:
		for _, kv := range t.Object.KeyVals {
			if kv.KeyString != nil {
				queries = append(queries, kv.KeyString.Queries...)
			}
			queries = append(queries, kv.KeyQuery, kv.Val)
		}
	case gojq.TermTypeArray:
		queries = append(queries, t.Array.Query)
	case gojq.TermTypeUnary:
		if err := r.term(t.Unary.Term); err != nil {
			return err
		}
	case gojq.TermTypeFormat, gojq.TermTypeString:
		if t.Str != nil {
			queries = append(queries, t.Str.Queries...)
		}
	case gojq.TermTypeIf:
		queries = append(queries, t.If.Cond, t.If.Then, t.If.Else)
		for _, elif := range t.If.Elif {
			queries = append(queries, elif.Cond, elif.Then)
		}
	case gojq.TermTypeTry:
		queries = append(queries, t.Try.Body, t.Try.Catch)
	case gojq.TermTypeReduce:
		for _, p := range t.Reduce.Patterns {
			if err := r.pattern(p); err != nil {
				return err
			}
		}
		queries = append(queries, t.Reduce.Query, t.Reduce.Start, t.Reduce.Update)
	case gojq.TermTypeForeach:
		for _, p := range t.Foreach.Patterns {
			if err := r.pattern(p); err != nil {
				return err
			}
		}
		queries = append(queries, t.Foreach.Query, t.Foreach.Start, t.Foreach.Update, t.Foreach.Extract)
	case gojq.TermTypeLabel:
		queries = append(queries, t.Label.Body)
	case gojq.TermTypeQuery:
		queries = append(queries, t.Query)
	}
	for _, q := range queries {
		if err := r.query(q); err != nil {
			return err
		}
	}
	for _, suffix := range t.SuffixList {
		if err := r.index(suffix.Index); err != nil {
			return err
		}
	}
	return nil
}

func (r *rewriter) index(x *gojq.Index) error {
	if x == nil {
		return nil
	}
	if x.Str != nil {
		for _, q := range x.Str.Queries {
			if err := r.query(q); err != nil {
				return err
			}
		}
	}
	if err := r.query(x.Start); err != nil {
		return err
	}
	return r.query(x.End)
}

func (r *rewriter) pattern(p *gojq.Pattern) error {
	if p == nil {
		return nil
	}
	if p.Name != "" && !r.trusted {
		if err := checkUserName(p.Name, false); err != nil {
			return err
		}
	}
	for _, item := range p.Array {
		if err := r.pattern(item); err != nil {
			return err
		}
	}
	for _, kv := range p.Object {
		if kv.KeyString != nil {
			for _, q := range kv.KeyString.Queries {
				if err := r.query(q); err != nil {
					return err
				}
			}
		}
		if err := r.query(kv.KeyQuery); err != nil {
			return err
		}
		if err := r.pattern(kv.Val); err != nil {
			return err
		}
	}
	return nil
}
