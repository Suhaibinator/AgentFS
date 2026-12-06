// Package gh implements a GitHub CLI compatible gh command for the AgentFS
// shell. It is native: commands call the scm.Forge capability of the
// mounted repository's provider, so requests go only to that provider's
// configured host with the host's credentials, and nothing runs on, reads
// from or writes to the host machine. Output follows gh's non-terminal
// output (tab-separated tables, raw --jq scalars) and exit statuses.
//
// The framework (this file, flags, registry, resolution, policy, export,
// tables and errors) is shared. Commands live in per-group files: pr_read.go,
// pr_write.go, issue.go, repo.go, run.go and api.go.
package gh

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/Suhaibinator/AgentFS/internal/safejq"
	"github.com/Suhaibinator/AgentFS/shell"
)

// Config is the host's gh policy. The zero value allows reads and the
// default writes on mounted repositories only.
type Config struct {
	// ReadOnly refuses every command that changes remote state.
	ReadOnly bool
	// Enable lists gated operations the host allows, by command path, such
	// as "pr merge", "pr close", "pr reopen", "issue close", "issue reopen".
	Enable []string
	// Authorize optionally allows -R and URL selectors for repositories that
	// are not mounted. Mounted repositories are always authorized. host is
	// the forge web host (such as "github.com") and repo is "OWNER/NAME".
	Authorize func(ctx context.Context, host, repo string) bool
	// ClockSkew is the tolerance used when matching a retried write against
	// remote timestamps, which GitHub records to the second. Zero means 5
	// seconds. An identical write by the same account within ClockSkew
	// before an invocation was prepared is treated as that invocation's.
	ClockSkew time.Duration
	// MaxAttemptDuration bounds how long one attempt of an invocation runs,
	// so a retry matches only remote writes made before an earlier attempt
	// could have ended. Zero means 10 minutes.
	MaxAttemptDuration time.Duration
	// Now returns the current time; nil uses time.Now.
	Now func() time.Time
	// JQ bounds --jq evaluation; zero fields use safejq.DefaultLimits.
	JQ safejq.Limits
	// MaxTemplateOutput bounds --template output in bytes; zero means 16 MiB.
	MaxTemplateOutput int64
	// MaxOutput bounds any single command's buffered output in bytes, such
	// as a diff or a log; zero means 32 MiB.
	MaxOutput int64
}

// Form is the usage summary shown by the shell's help and diagnostics.
const Form = "gh <command> <subcommand> [flags]  (pr, issue, repo, run, api, auth status; see gh help)"

// Register adds gh to engine with cfg.
func Register(engine *shell.Engine, cfg Config) {
	engine.Commands["gh"] = New(cfg)
	if engine.Forms == nil {
		engine.Forms = map[string]string{}
	}
	engine.Forms["gh"] = Form
}

// New returns the gh command.
func New(cfg Config) shell.Command {
	c := cfg
	return func(ctx context.Context, call *shell.Call) error {
		inv := &Invocation{Call: call, Config: &c, Stdout: call.Stdout, Stderr: call.Stderr}
		err := inv.dispatch(ctx, call.Args)
		if errors.Is(err, shell.ErrBrokenPipe) {
			// The reader of gh ... | head has finished. The shell ends
			// gh as SIGPIPE would, and gh reports nothing.
			return err
		}
		if code := finish(ctx, call.Stderr, inv, err); code != ExitOK {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return shell.Exit(code)
		}
		return nil
	}
}

// Invocation is one gh command execution. Runners use it to resolve the
// repository, check policy, read flags and write output.
type Invocation struct {
	Call   *shell.Call
	Config *Config
	Spec   *Spec
	Flags  *FlagSet
	Stdout io.Writer
	Stderr io.Writer
	// Exporter is non-nil when --json was given; runners then call
	// inv.Exporter.Write instead of printing their normal output.
	Exporter *Exporter

	node         *node
	repoSelector string
	repo         *Repo
}

// Now returns the policy clock.
func (inv *Invocation) Now() time.Time {
	if inv.Config.Now != nil {
		return inv.Config.Now()
	}
	return time.Now()
}

// ClockSkew returns the tolerance for matching remote timestamps.
func (inv *Invocation) ClockSkew() time.Duration {
	if inv.Config.ClockSkew > 0 {
		return inv.Config.ClockSkew
	}
	return 5 * time.Second
}

// MaxAttemptDuration returns the longest an attempt of an invocation runs.
func (inv *Invocation) MaxAttemptDuration() time.Duration {
	if inv.Config.MaxAttemptDuration > 0 {
		return inv.Config.MaxAttemptDuration
	}
	return 10 * time.Minute
}

// MaxOutput is the bound for buffered command output.
func (inv *Invocation) MaxOutput() int64 {
	if inv.Config.MaxOutput > 0 {
		return inv.Config.MaxOutput
	}
	return 32 << 20
}

// Stdin returns the command's standard input, or nil when there is none.
// Commands read it for --body-file - and similar flags.
func (inv *Invocation) Stdin() io.Reader {
	if inv.Call == nil || !inv.Call.HasStdin {
		return nil
	}
	return inv.Call.Stdin
}

// ReadStdin reads standard input up to limit bytes.
func (inv *Invocation) ReadStdin(limit int64) (string, error) {
	in := inv.Stdin()
	if in == nil {
		return "", nil
	}
	data, err := io.ReadAll(io.LimitReader(in, limit+1))
	if err != nil {
		return "", err
	}
	if int64(len(data)) > limit {
		return "", fmt.Errorf("standard input exceeds %d bytes", limit)
	}
	return string(data), nil
}

func (inv *Invocation) dispatch(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return writeHelp(inv.Stdout, root)
	}
	switch args[0] {
	case "--help", "-h":
		return writeHelp(inv.Stdout, root)
	case "--version":
		return printVersion(inv.Stdout)
	}
	n, rest := lookup(args)
	inv.node = n
	if n == root {
		inv.node = root
		if strings.HasPrefix(args[0], "-") {
			return FlagErrorf("unknown flag: %s", args[0])
		}
		return unknownCommand(root, args[0])
	}
	if n.spec == nil && len(n.children) > 0 {
		// A group: gh prints help for "gh pr" and rejects unknown subcommands.
		if len(rest) == 0 || rest[0] == "--help" || rest[0] == "-h" {
			if n.unsupported != "" || allUnsupported(n) {
				return n.unsupportedError()
			}
			return writeHelp(inv.Stdout, n)
		}
		if strings.HasPrefix(rest[0], "-") {
			if n.unsupported != "" || allUnsupported(n) {
				return n.unsupportedError()
			}
			return FlagErrorf("unknown flag: %s", rest[0])
		}
		if allUnsupported(n) {
			return n.unsupportedError()
		}
		return unknownCommand(n, rest[0])
	}
	if n.spec == nil {
		return n.unsupportedError()
	}
	return inv.runLeaf(ctx, n, rest)
}

func allUnsupported(n *node) bool {
	if n.spec != nil {
		return false
	}
	if len(n.children) == 0 {
		return true
	}
	for _, c := range n.children {
		if !allUnsupported(c) {
			return false
		}
	}
	return true
}

func unknownCommand(n *node, name string) error {
	msg := fmt.Sprintf("unknown command %q for %q", name, n.path())
	var suggestions []string
	for _, c := range n.children {
		if c.unsupported == "" && (c.spec == nil || !c.spec.Hidden) && (strings.HasPrefix(c.name, name) || levenshtein(c.name, name) <= 2) {
			suggestions = append(suggestions, c.name)
		}
	}
	slices.Sort(suggestions)
	if len(suggestions) > 0 {
		msg += "\n\nDid you mean this?\n\t" + strings.Join(suggestions, "\n\t")
	}
	return errors.New(msg)
}

func (inv *Invocation) runLeaf(ctx context.Context, n *node, args []string) error {
	spec := n.spec
	inv.Spec = spec
	f := newFlagSet()
	run := spec.Setup(f)
	var help, web, editor bool
	var jsonFields []string
	var jq, tmpl string
	if spec.RepoFlag {
		f.String(&inv.repoSelector, "repo", "R", "", "Select another repository using the [HOST/]OWNER/REPO format").ValueName = "[HOST/]OWNER/REPO"
		f.Lookup("repo").Inherited = true
	}
	if len(spec.JSONFields) > 0 {
		f.StringSlice(&jsonFields, "json", "", nil, "Output JSON with the specified fields").ValueName = "fields"
		short := "q"
		tshort := "t"
		if spec.JSONNoShorthand {
			short, tshort = "", ""
		}
		f.String(&jq, "jq", short, "", "Filter JSON output using a jq expression").ValueName = "expression"
		f.String(&tmpl, "template", tshort, "", "Format JSON output using a Go template; see \"gh help formatting\"")
	}
	if spec.WebFlag {
		f.Bool(&web, "web", "w", false, "Open in the browser (not supported in AgentFS)")
	}
	if spec.EditorFlag {
		f.Bool(&editor, "editor", "e", false, "Use an editor (not supported in AgentFS)")
	}
	f.Bool(&help, "help", "h", false, "Show help for command").Inherited = true
	inv.Flags = f
	positional, err := f.Parse(args)
	if err != nil {
		if flagErr, ok := errors.AsType[*FlagError](err); ok && flagErr.Error() == "flag needs an argument: --json" && len(spec.JSONFields) > 0 {
			return jsonFieldsError(spec.JSONFields)
		}
		return err
	}
	if help {
		return writeHelp(inv.Stdout, n)
	}
	if web {
		return Unsupportedf("--web is not supported in AgentFS because there is no browser; omit --web to print the result")
	}
	if editor {
		return Unsupportedf("--editor is not supported in AgentFS because there is no editor; pass the text with flags such as --body or --body-file")
	}
	if spec.Args != nil {
		if err := spec.Args(positional); err != nil {
			return err
		}
	}
	if len(spec.JSONFields) > 0 {
		exporter, err := newExporter(inv, spec.JSONFields, jsonFields, f.Changed("json"), jq, f.Changed("jq"), tmpl, f.Changed("template"))
		if err != nil {
			return err
		}
		inv.Exporter = exporter
	}
	if err := inv.Require(spec.Path, spec.Access); err != nil {
		return err
	}
	if run == nil {
		return fmt.Errorf("gh %s: internal error: command has no runner", spec.Path)
	}
	return run(ctx, inv, positional)
}

// Require checks the host policy for an operation, such as "pr merge" at
// Gated access. The framework checks each command's Spec.Access before it
// runs; commands call Require again when a flag needs stricter access (for
// example "pr merge --delete-branch").
func (inv *Invocation) Require(operation string, access Access) error {
	switch access {
	case Read:
		return nil
	case Write:
		if inv.Config.ReadOnly {
			return &PolicyError{Operation: operation, ReadOnly: true}
		}
		return nil
	default:
		if inv.Config.ReadOnly {
			return &PolicyError{Operation: operation, ReadOnly: true}
		}
		if !slices.Contains(inv.Config.Enable, operation) {
			return &PolicyError{Operation: operation}
		}
		return nil
	}
}

// Capability returns a forge's optional domain interface, such as
// scm.PullRequestReader, or an error naming the command.
func Capability[T any](inv *Invocation, repo *Repo) (T, error) {
	if capability, ok := repo.Forge.(T); ok {
		return capability, nil
	}
	var zero T
	path := "this command"
	if inv.Spec != nil {
		path = "gh " + inv.Spec.Path
	}
	return zero, Unsupportedf("%s is not supported by the provider of %s", path, repo.FullName())
}

func levenshtein(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}
