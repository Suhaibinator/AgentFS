package shell

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Suhaibinator/AgentFS/scm"
)

type findExpression func(*findEntry) (bool, error)

type findStatFields uint8

const (
	findStatSize findStatFields = 1 << iota
	findStatTime
)

type findParser struct {
	call                                       *Call
	args                                       []string
	minDepth, maxDepth                         int
	explicitAction, depthFirst, prune, deletes bool
	statFields                                 findStatFields
	execs                                      []*findExec
	newer                                      []*findNewer
}

type findEntry struct {
	ctx    context.Context
	target string
	node   scm.Entry
	pruned bool
	walker *findWalker

	loaded   findStatFields
	reported bool
	size     uint64
	sizeErr  error
	modified time.Time
	timeErr  error
}

type findWalker struct {
	parser *findParser
	expr   findExpression
	failed bool
}

func find(ctx context.Context, call *Call) error {
	args := call.Args
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	var roots []string
	for len(args) > 0 && !strings.HasPrefix(args[0], "-") && args[0] != "!" && args[0] != "(" && args[0] != ")" {
		roots = append(roots, args[0])
		args = args[1:]
	}
	if len(roots) == 0 {
		roots = []string{"."}
	}

	p := &findParser{call: call, args: args, maxDepth: -1}
	var expr findExpression = findTrue
	if len(args) != 0 {
		var err error
		expr, err = p.or(0)
		if err != nil {
			return err
		}
		if len(p.args) != 0 {
			return usageErrorf("unexpected expression %q", p.args[0])
		}
	}
	if p.deletes && p.prune && !p.depthFirst {
		return usageErrorf("-delete implies -depth, which disables -prune. Add -depth to run this expression anyway")
	}
	p.depthFirst = p.depthFirst || p.deletes
	for _, newer := range p.newer {
		var err error
		newer.referenceTime, err = call.FS.ModTime(ctx, newer.reference)
		if err != nil {
			return err
		}
	}

	w := findWalker{parser: p, expr: expr}
	for _, root := range roots {
		entry, err := call.statEditPath(ctx, root)
		if err != nil {
			if err := w.pathError(ctx, root, err); err != nil {
				return err
			}
			continue
		}
		if err := w.walk(ctx, root, entry, 0); err != nil {
			return err
		}
	}
	for _, action := range p.execs {
		if err := action.flush(ctx, &w); err != nil {
			return err
		}
	}
	if w.failed {
		return Exit(1)
	}
	return nil
}

func (p *findParser) peek() string {
	if len(p.args) == 0 {
		return ""
	}
	return p.args[0]
}

func (p *findParser) take() string {
	value := p.args[0]
	p.args = p.args[1:]
	return value
}

func (p *findParser) or(depth int) (findExpression, error) {
	first, err := p.and(depth)
	if err != nil || (p.peek() != "-o" && p.peek() != "-or") {
		return first, err
	}
	arms := []findExpression{first}
	for p.peek() == "-o" || p.peek() == "-or" {
		p.take()
		next, err := p.and(depth)
		if err != nil {
			return nil, err
		}
		arms = append(arms, next)
	}
	return func(e *findEntry) (bool, error) {
		for _, arm := range arms {
			if matched, err := arm(e); err != nil || matched {
				return matched, err
			}
		}
		return false, nil
	}, nil
}

func (p *findParser) and(depth int) (findExpression, error) {
	first, err := p.unary(depth)
	if err != nil {
		return nil, err
	}
	tests := []findExpression{first}
	for len(p.args) != 0 {
		switch p.peek() {
		case ")", "-o", "-or":
			return findAll(tests), nil
		case "-a", "-and":
			p.take()
		}
		next, err := p.unary(depth)
		if err != nil {
			return nil, err
		}
		tests = append(tests, next)
	}
	return findAll(tests), nil
}

func findAll(tests []findExpression) findExpression {
	if len(tests) == 1 {
		return tests[0]
	}
	return func(e *findEntry) (bool, error) {
		for _, test := range tests {
			if matched, err := test(e); err != nil || !matched {
				return matched, err
			}
		}
		return true, nil
	}
}

func (p *findParser) unary(depth int) (findExpression, error) {
	if depth >= 64 {
		return nil, usageErrorf("find expression nesting exceeds 64 levels")
	}
	if len(p.args) == 0 {
		return nil, usageErrorf("expected a find expression")
	}
	option := p.take()
	switch option {
	case "-not", "!":
		test, err := p.unary(depth + 1)
		if err != nil {
			return nil, err
		}
		return func(e *findEntry) (bool, error) {
			matched, err := test(e)
			return !matched, err
		}, nil
	case "(":
		test, err := p.or(depth + 1)
		if err != nil {
			return nil, err
		}
		if p.peek() != ")" {
			return nil, usageErrorf("expected ')' to close find expression")
		}
		p.take()
		return test, nil
	case "-print", "-print0":
		p.explicitAction = true
		separator := "\n"
		if option == "-print0" {
			separator = "\x00"
		}
		return func(e *findEntry) (bool, error) {
			return true, p.print(e.ctx, e.target+separator)
		}, nil
	case "-prune":
		p.prune = true
		return func(e *findEntry) (bool, error) { e.pruned = true; return true, nil }, nil
	case "-depth":
		p.depthFirst = true
		return findTrue, nil
	case "-delete":
		p.explicitAction, p.deletes = true, true
		return findDelete, nil
	case "-empty":
		p.statFields |= findStatSize
		return findEmpty, nil
	case "-exec":
		p.explicitAction = true
		return p.exec()
	case "-true":
		return findTrue, nil
	case "-false":
		return func(*findEntry) (bool, error) { return false, nil }, nil
	case "-name", "-iname", "-path", "-ipath", "-type", "-mindepth", "-maxdepth", "-size", "-newer":
		if len(p.args) == 0 {
			return nil, usageErrorf("%s requires an argument", option)
		}
		return p.predicate(option, p.take())
	default:
		return nil, usageErrorf("unsupported expression %q", option)
	}
}

func (p *findParser) print(ctx context.Context, line string) error {
	// Fail at the offending -print, before a subsequent -delete. Flushing
	// here would expose a partially filled block to later -size tests.
	if out, ok := p.call.Stdout.(*bufferedUtilityOutput); ok && p.deletes {
		w := outputRedirect(out)
		// Refresh the append offset once per block. Both -exec and
		// diagnostics flush the block before other writes can intervene.
		if out.Buffered() == 0 {
			if err := w.prepare(ctx); err != nil {
				return err
			}
		}
		if err := w.checkSize(out.Buffered() + len(line)); err != nil {
			return err
		}
	}
	return writeText(p.call.Stdout, line)
}

func (p *findParser) predicate(option, value string) (findExpression, error) {
	switch option {
	case "-name", "-iname", "-path", "-ipath":
		basename := option == "-name" || option == "-iname"
		fold := option == "-iname" || option == "-ipath"
		matches, err := compileFindGlob(value, fold, usesUTF8Locale(p.call.FS.State.Env))
		if err != nil {
			return nil, usageErrorf("invalid %s pattern %q: %v", option, value, err)
		}
		return func(e *findEntry) (bool, error) {
			name := e.target
			if basename {
				name = path.Base(name)
			}
			return matches(name), nil
		}, nil
	case "-type":
		mode, err := findType(value)
		if err != nil {
			return nil, err
		}
		return func(e *findEntry) (bool, error) { return e.node.Mode.Type() == mode, nil }, nil
	case "-mindepth", "-maxdepth":
		depth, err := parseDepth(option, value)
		if err != nil {
			return nil, err
		}
		if option == "-mindepth" {
			p.minDepth = depth
		} else {
			p.maxDepth = depth
		}
		return findTrue, nil
	case "-size":
		p.statFields |= findStatSize
		return findSize(value)
	case "-newer":
		p.statFields |= findStatTime
		newer := &findNewer{reference: value}
		p.newer = append(p.newer, newer)
		return newer.matches, nil
	default:
		panic("unrecognized find predicate")
	}
}

func findTrue(*findEntry) (bool, error) { return true, nil }

func findType(value string) (fs.FileMode, error) {
	switch value {
	case "d":
		return fs.ModeDir, nil
	case "f":
		return 0, nil
	case "l":
		return fs.ModeSymlink, nil
	case "c":
		return fs.ModeDevice | fs.ModeCharDevice, nil
	default:
		return 0, usageErrorf("unsupported file type %q", value)
	}
}

func compileFindGlob(value string, fold, utf8 bool) (func(string) bool, error) {
	if !utf8 {
		value = patternBytes(value)
	}
	primary, err := compileGlobPattern(value, posixDialect{fnmatch: true, unicodeClasses: utf8, ignoreCase: fold})
	if err != nil {
		return nil, err
	}
	if !utf8 {
		return func(name string) bool { return primary.MatchString(patternBytes(name)) }, nil
	}
	// GNU find also tries a byte match after a wide-character mismatch.
	// For example, in C.UTF-8 both '?' and '??' match a two-byte letter.
	if !strings.ContainsAny(value, "?[") {
		return primary.MatchString, nil
	}
	bytePattern := patternBytes(value)
	fallback, err := compileGlobPattern(bytePattern, posixDialect{fnmatch: true, ignoreCase: fold})
	if err != nil {
		// A valid character range can be invalid when split into bytes.
		return primary.MatchString, nil
	}
	// A multibyte bracket member can change the pattern's meaning
	// even when the path itself contains only ASCII bytes.
	differentPattern := bytePattern != value
	return func(name string) bool {
		if primary.MatchString(name) {
			return true
		}
		input := patternBytes(name)
		return (differentPattern || input != name) && fallback.MatchString(input)
	}, nil
}

// Load fields independently so -newer can short-circuit a blob read.
// With explicit actions, GNU find reuses a single stat result even after
// -exec or -delete. Defer errors until the corresponding predicate runs.
func (e *findEntry) stat(fields findStatFields) {
	p := e.walker.parser
	if p.explicitAction {
		fields = p.statFields
	}
	fields &^= e.loaded
	e.loaded |= fields
	if fields&findStatTime != 0 {
		e.modified, e.timeErr = p.call.FS.ModTime(e.ctx, e.target)
	}
	if fields&findStatSize == 0 {
		return
	}
	switch {
	case e.node.Mode.IsDir():
		// Directory allocation is filesystem-dependent. Represent each
		// virtual directory by one 4 KiB metadata block, even when empty.
		e.size = 4 << 10
	case e.node.Mode.IsRegular(), e.node.Mode.Type() == fs.ModeSymlink:
		data, err := p.call.FS.ReadBlob(e.ctx, e.target)
		e.size, e.sizeErr = uint64(len(data)), err
	}
}

// A failed stat makes this test false and the command unsuccessful. The
// remaining expression (in particular -o) can still run for this entry.
func (e *findEntry) test(match bool, err error) (bool, error) {
	if err == nil {
		return match, nil
	}
	if _, ok := errors.AsType[*fs.PathError](err); !ok || isLimitError(err) || isContextInterruption(err) {
		return false, err
	}
	if e.reported {
		return false, nil
	}
	// A diagnostic can write to the entry or let a pipeline reader change
	// it. Complete any pending stat before a later predicate sees the change.
	if e.loaded != 0 {
		e.stat(e.walker.parser.statFields)
	}
	e.reported = true
	return false, e.walker.pathError(e.ctx, e.target, err)
}

func findEmpty(e *findEntry) (bool, error) {
	if e.node.Mode.IsDir() {
		children, err := e.walker.parser.call.FS.ReadDir(e.ctx, e.target)
		return e.test(len(children) == 0, err)
	}
	if !e.node.Mode.IsRegular() {
		return false, nil
	}
	e.stat(findStatSize)
	return e.test(e.size == 0, e.sizeErr)
}

func findSize(value string) (findExpression, error) {
	input := value
	comparison := byte('=')
	if len(value) > 0 && (value[0] == '+' || value[0] == '-') {
		comparison, value = value[0], value[1:]
	}
	unit := uint64(512)
	if len(value) > 0 {
		units := map[byte]uint64{'b': 512, 'c': 1, 'w': 2, 'k': 1 << 10, 'M': 1 << 20, 'G': 1 << 30, 'T': 1 << 40, 'P': 1 << 50}
		if size, ok := units[value[len(value)-1]]; ok {
			unit, value = size, value[:len(value)-1]
		}
	}
	target, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return nil, usageErrorf("invalid -size argument %q", input)
	}
	return func(e *findEntry) (bool, error) {
		e.stat(findStatSize)
		if e.sizeErr != nil {
			return e.test(false, e.sizeErr)
		}
		size := (e.size + unit - 1) / unit
		switch comparison {
		case '+':
			return size > target, nil
		case '-':
			return size < target, nil
		default:
			return size == target, nil
		}
	}, nil
}

type findNewer struct {
	reference     string
	referenceTime time.Time
}

func (n *findNewer) matches(e *findEntry) (bool, error) {
	e.stat(findStatTime)
	return e.test(e.modified.After(n.referenceTime), e.timeErr)
}

func findDelete(e *findEntry) (bool, error) {
	call := e.walker.parser.call
	filesystem := call.FS
	if e.node.Mode.IsDir() {
		// GNU find skips the literal starting "." before trying to remove
		// the directory, even when -maxdepth left children behind.
		if e.target == "." {
			return true, nil
		}
		if path.Base(e.target) == "." {
			return false, e.walker.diagnostic(e.ctx, fmt.Errorf("cannot delete %s: Invalid argument", call.quoteFindPath(e.target)))
		}
		children, err := filesystem.ReadDir(e.ctx, e.target)
		if err != nil {
			return false, err
		}
		if len(children) != 0 || path.Base(e.target) == ".." {
			err := fmt.Errorf("cannot delete %s: Directory not empty", call.quoteFindPath(e.target))
			return false, e.walker.diagnostic(e.ctx, err)
		}
	}
	if err := call.removePath(e.ctx, e.target, e.node.Mode.IsDir()); err != nil {
		return false, e.walker.diagnostic(e.ctx, err)
	}
	if r := call.shell; r != nil {
		r.files.unlink(filesystem.Abs(e.target))
	}
	return true, nil
}

func (w *findWalker) walk(ctx context.Context, target string, node scm.Entry, depth int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p := w.parser
	e := &findEntry{ctx: ctx, target: target, node: node, walker: w}
	// Starting points and directories already have stat data on entry.
	// Other children can defer it until a predicate needs more than type.
	if p.explicitAction && depth >= p.minDepth && (depth == 0 || node.Mode.IsDir()) {
		e.stat(p.statFields)
	}
	visit := func() error {
		if depth < p.minDepth {
			return nil
		}
		match, err := w.expr(e)
		if err != nil {
			return err
		}
		if match && !p.explicitAction {
			return writeText(p.call.Stdout, target+"\n")
		}
		return nil
	}
	if !p.depthFirst {
		if err := visit(); err != nil {
			return err
		}
	}
	if node.Mode.IsDir() && (p.depthFirst || !e.pruned) && (p.maxDepth < 0 || depth < p.maxDepth) {
		children, err := p.call.FS.ReadDir(ctx, target)
		if err != nil {
			return w.pathError(ctx, target, err)
		}
		prefix := target
		if !strings.HasSuffix(prefix, "/") {
			prefix += "/"
		}
		for _, child := range children {
			if err := w.walk(ctx, prefix+child.Name, child, depth+1); err != nil {
				return err
			}
		}
	}
	if p.depthFirst {
		return visit()
	}
	return nil
}

func (w *findWalker) pathError(ctx context.Context, name string, err error) error {
	if isLimitError(err) || isContextInterruption(err) {
		return err
	}
	reason, _ := linuxError(err)
	return w.diagnostic(ctx, fmt.Errorf("%s: %s", w.parser.call.quoteFindPath(name), reason))
}

func (w *findWalker) diagnostic(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || isLimitError(err) {
		return err
	}
	w.failed = true
	return reportTextOperand(w.parser.call, "find", err)
}

type findExec struct {
	template   []string
	batch      []string
	batchBytes int
	plus       bool
}

func (p *findParser) exec() (findExpression, error) {
	end := -1
	for i, arg := range p.args {
		if arg == ";" || arg == "+" && i > 0 && p.args[i-1] == "{}" {
			end = i
			break
		}
	}
	if end <= 0 {
		return nil, usageErrorf("-exec requires a registered command and a terminating ';' or '{} +'")
	}
	template, plus := p.args[:end], p.args[end] == "+"
	p.args = p.args[end+1:]
	if p.call.shell == nil || p.call.shell.engine.Commands[template[0]] == nil {
		return nil, usageErrorf("-exec command %q is not registered", template[0])
	}
	if strings.Contains(template[0], "{}") {
		return nil, usageErrorf("-exec requires a fixed command name")
	}
	action := &findExec{template: template, plus: plus}
	if plus {
		if len(template) < 2 || template[len(template)-1] != "{}" ||
			slices.ContainsFunc(template[:len(template)-1], func(arg string) bool { return strings.Contains(arg, "{}") }) {
			return nil, usageErrorf("-exec ... + requires one '{}' immediately before '+'")
		}
		action.template = template[:len(template)-1]
		p.execs = append(p.execs, action)
	}
	return action.run, nil
}

func (a *findExec) run(e *findEntry) (bool, error) {
	if !a.plus {
		args := make([]string, len(a.template))
		remaining := maxExpansionBytes
		for i, arg := range a.template {
			length := len(arg) + strings.Count(arg, "{}")*(len(e.target)-2) + 1
			if length > remaining {
				return false, fmt.Errorf("find -exec arguments exceed %d bytes", maxExpansionBytes)
			}
			remaining -= length
			args[i] = strings.ReplaceAll(arg, "{}", e.target)
		}
		status, err := e.walker.parser.call.invokeUtility(e.ctx, args)
		return status == 0, err
	}
	if a.batchBytes+len(e.target)+1 > 128<<10 && len(a.batch) > 0 {
		if err := a.flush(e.ctx, e.walker); err != nil {
			return false, err
		}
	}
	a.batch = append(a.batch, e.target)
	a.batchBytes += len(e.target) + 1
	return true, nil
}

func (a *findExec) flush(ctx context.Context, w *findWalker) error {
	if len(a.batch) == 0 {
		return nil
	}
	args := make([]string, 0, len(a.template)+len(a.batch))
	args = append(args, a.template...)
	args = append(args, a.batch...)
	clear(a.batch)
	a.batch, a.batchBytes = a.batch[:0], 0
	status, err := w.parser.call.invokeUtility(ctx, args)
	if err == nil && status != 0 {
		w.failed = true
	}
	return err
}
