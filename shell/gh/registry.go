package gh

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// Access classifies a command for the host's write policy.
type Access int

const (
	// Read commands never change remote state. Local-only changes, such as
	// gh pr checkout switching the mount's branch, are also Read.
	Read Access = iota
	// Write commands change remote state in ways that are allowed by default:
	// creating and editing pull requests and issues, comments and reviews.
	// A read-only host refuses them.
	Write
	// Gated commands are destructive or hard to undo, such as merging and
	// closing. The host must enable each one by name (Config.Enable).
	Gated
)

// Runner runs a parsed command. args are the positional arguments after
// flags. Runners write to inv.Stdout and report failures by returning
// errors (see errors.go); they never write to the host's streams.
type Runner func(ctx context.Context, inv *Invocation, args []string) error

// Spec describes one gh leaf command. Each group file registers its specs
// from init with AddCommand.
type Spec struct {
	// Path is the command path without "gh", such as "pr list".
	Path string
	// Aliases are alternative names for the last path element, such as "ls".
	Aliases []string
	// Use is the usage line after the command path, such as
	// "[<number> | <url> | <branch>] [flags]".
	Use string
	// Short is the one-line description; Long and Example extend help.
	Short, Long, Example string
	// Access selects the policy check made before Run. Commands whose access
	// depends on flags call inv.Require for the stricter operation.
	Access Access
	// RepoFlag adds -R, --repo [HOST/]OWNER/REPO.
	RepoFlag bool
	// JSONFields enables --json, --jq and --template with gh's field names.
	JSONFields []string
	// JSONNoShorthand omits -q and -t, as gh does for some commands.
	JSONNoShorthand bool
	// WebFlag and EditorFlag add gh's -w, --web and -e, --editor flags, which
	// are refused because AgentFS has no browser or editor.
	WebFlag, EditorFlag bool
	// Args validates the positional arguments; nil accepts any.
	Args func(args []string) error
	// Hidden omits the command from help listings (used by tests).
	Hidden bool
	// Setup defines the command's own flags and returns its Runner. It is
	// required and must return a non-nil Runner.
	Setup func(f *FlagSet) Runner
}

// node is a command in the tree. Groups (pr, issue, ...) have children;
// leaves have a spec or an unsupported message.
type node struct {
	name        string
	aliases     []string
	short       string
	parent      *node
	children    []*node
	spec        *Spec
	unsupported string
}

func (n *node) path() string {
	if n.parent == nil {
		return "gh"
	}
	return n.parent.path() + " " + n.name
}

func (n *node) child(name string) *node {
	for _, c := range n.children {
		if c.name == name || slices.Contains(c.aliases, name) {
			return c
		}
	}
	return nil
}

// root is built during package variable initialization, before any init
// function registers commands.
var root = buildRoot()

// groups lists the top-level commands AgentFS implements, in help order.
var groups = []struct{ name, short string }{
	{"pr", "Manage pull requests"},
	{"issue", "Manage issues"},
	{"repo", "View repositories"},
	{"run", "View recent GitHub Actions workflow runs"},
	{"api", "Make an authenticated GitHub API request"},
	{"auth", "Show authentication status"},
	{"version", "Show gh version"},
	{"help", "Help about any command"},
}

// unsupportedCommands are gh commands AgentFS recognizes but does not
// provide. A group that implements one registers a Spec, which takes
// precedence.
var unsupportedCommands = map[string]string{
	"alias": "", "attestation": "", "browse": "it opens a web browser", "cache": "",
	"codespace": "", "completion": "", "config": "configuration is managed by the host",
	"extension": "extensions run host programs", "gist": "", "gpg-key": "", "label": "",
	"org": "", "project": "", "release": "", "ruleset": "", "search": "", "secret": "",
	"ssh-key": "", "status": "", "variable": "", "workflow": "", "preview": "",
	"agent-task": "", "copilot": "",
	"auth login": "credentials are managed by the host", "auth logout": "credentials are managed by the host",
	"auth refresh": "credentials are managed by the host", "auth setup-git": "Git credentials are managed by the host",
	"auth switch": "credentials are managed by the host", "auth token": "credentials are never exposed to the session",
	"pr lock": "", "pr unlock": "", "pr update-branch": "", "pr revert": "",
	"issue delete": "", "issue develop": "", "issue edit": "", "issue lock": "", "issue pin": "",
	"issue status": "", "issue transfer": "", "issue unlock": "", "issue unpin": "",
	"repo archive": "", "repo autolink": "", "repo clone": "repositories are mounted by the host",
	"repo create": "", "repo delete": "", "repo deploy-key": "", "repo edit": "",
	"repo fork": "forks are not supported", "repo gitignore": "", "repo license": "", "repo list": "",
	"repo rename": "", "repo set-default": "", "repo sync": "", "repo unarchive": "",
	"run cancel": "", "run delete": "", "run download": "", "run rerun": "", "run watch": "",
}

func buildRoot() *node {
	r := &node{name: "gh", short: "Work with GitHub from the AgentFS shell."}
	for _, g := range groups {
		r.children = append(r.children, &node{name: g.name, short: g.short, parent: r})
	}
	for path, reason := range unsupportedCommands {
		ensureIn(r, path).unsupported = reason
	}
	return r
}

// ensure returns the node for path, creating intermediate nodes.
func ensure(path string) *node { return ensureIn(root, path) }

func ensureIn(n *node, path string) *node {
	for _, name := range strings.Fields(path) {
		c := n.child(name)
		if c == nil {
			c = &node{name: name, parent: n}
			n.children = append(n.children, c)
		}
		n = c
	}
	return n
}

// AddCommand adds a command. It panics on a duplicate, so conflicting
// registrations fail every test.
func AddCommand(spec Spec) {
	n := ensure(spec.Path)
	if n.spec != nil {
		panic("gh: duplicate command " + spec.Path)
	}
	if spec.Setup == nil {
		panic("gh: command " + spec.Path + " has no Setup")
	}
	if len(n.children) > 0 {
		panic("gh: command " + spec.Path + " has subcommands")
	}
	s := spec
	n.spec, n.unsupported, n.aliases, n.short = &s, "", spec.Aliases, spec.Short
}

// lookup walks args to the deepest matching command and returns the
// remaining arguments. As cobra does, a group's persistent -R/--repo flag
// (on pr, issue and run) may precede the subcommand name; it is kept for the
// leaf command to parse.
func lookup(args []string) (*node, []string) {
	n := root
	var carried []string
	for len(args) > 0 && len(n.children) > 0 {
		i := 0
		if n.persistentRepo() {
			i = skipPersistentFlags(args)
		}
		if i >= len(args) {
			break
		}
		c := n.child(args[i])
		if c == nil {
			break
		}
		carried = append(carried, args[:i]...)
		n, args = c, args[i+1:]
	}
	if len(carried) == 0 {
		return n, args
	}
	return n, append(carried, args...)
}

// persistentRepo reports whether a group carries gh's persistent -R flag,
// which cmdutil.EnableRepoOverride adds to groups whose commands take it.
func (n *node) persistentRepo() bool {
	if n == root || n.spec != nil {
		return false
	}
	for _, c := range n.children {
		if c.spec != nil && c.spec.RepoFlag {
			return true
		}
	}
	return false
}

// skipPersistentFlags returns the index of the first argument that is not a
// persistent -R/--repo flag or its value.
func skipPersistentFlags(args []string) int {
	i := 0
	for i < len(args) {
		switch a := args[i]; {
		case a == "-R" || a == "--repo":
			if i+1 >= len(args) {
				return len(args)
			}
			i += 2
		case strings.HasPrefix(a, "--repo=") || (strings.HasPrefix(a, "-R") && len(a) > 2):
			i++
		default:
			return i
		}
	}
	return i
}

func (n *node) unsupportedError() error {
	msg := fmt.Sprintf("%s is not supported in AgentFS", n.path())
	if n.unsupported != "" {
		msg += ": " + n.unsupported
	}
	return Unsupportedf("%s; run `gh help` for the supported commands", msg)
}

// ExactArgs, MaxArgs and NoArgs mirror cobra's argument validators.
func ExactArgs(n int) func([]string) error {
	return func(args []string) error {
		if len(args) != n {
			return FlagErrorf("accepts %d arg(s), received %d", n, len(args))
		}
		return nil
	}
}

// MaxArgs accepts at most n arguments.
func MaxArgs(n int) func([]string) error {
	return func(args []string) error {
		if len(args) > n {
			return FlagErrorf("accepts at most %d arg(s), received %d", n, len(args))
		}
		return nil
	}
}

// NoArgs accepts no arguments.
func NoArgs(args []string) error {
	if len(args) > 0 {
		return FlagErrorf("unknown argument %q; please quote all values that have spaces", args[0])
	}
	return nil
}
