package gh

// Help and usage layouts follow GitHub CLI v2.106.1 (MIT License, Copyright
// (c) 2019 GitHub Inc., github.com/cli/cli pkg/cmd/root/help.go and
// internal/ghcmd/cmd.go).

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
)

// CompatibleVersion is the GitHub CLI release whose output formats this
// implementation follows.
const CompatibleVersion = "2.106.1"

func init() {
	AddCommand(Spec{
		Path: "help", Use: "[command]", Short: "Help about any command",
		Setup: func(*FlagSet) Runner {
			return func(_ context.Context, inv *Invocation, args []string) error {
				if len(args) == 1 && args[0] == "formatting" {
					_, err := io.WriteString(inv.Stdout, formattingHelp)
					return err
				}
				n, rest := lookup(args)
				if len(rest) > 0 {
					return fmt.Errorf("unknown help topic %q", strings.Join(args, " "))
				}
				return writeHelp(inv.Stdout, n)
			}
		},
	})
	AddCommand(Spec{
		Path: "version", Short: "Show gh version", Args: NoArgs,
		Setup: func(*FlagSet) Runner {
			return func(_ context.Context, inv *Invocation, _ []string) error { return printVersion(inv.Stdout) }
		},
	})
}

func printVersion(w io.Writer) error {
	_, err := fmt.Fprintf(w, "gh version %s (AgentFS native implementation; a subset of GitHub CLI %s)\n", CompatibleVersion, CompatibleVersion)
	return err
}

// usageString is cobra's usage text as gh prints it after a usage error.
func usageString(n *node) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Usage:  %s", useLine(n))
	if subs := available(n); len(subs) > 0 {
		b.WriteString("\n\nAvailable commands:\n")
		for _, c := range subs {
			fmt.Fprintf(&b, "  %s\n", c.name)
		}
		return b.String()
	}
	if flags := nodeFlags(n); len(flags) > 0 {
		b.WriteString("\n\nFlags:\n")
		b.WriteString(indent(dedent(flagUsages(flags)), "  "))
	}
	return b.String()
}

func useLine(n *node) string {
	if n.spec == nil {
		if len(n.children) > 0 {
			return n.path() + " <command> [flags]"
		}
		return n.path()
	}
	use := n.spec.Use
	if use == "" {
		use = "[flags]"
	} else if !strings.Contains(use, "[flags]") {
		use += " [flags]"
	}
	return n.path() + " " + use
}

func available(n *node) []*node {
	var subs []*node
	for _, c := range n.children {
		if c.spec != nil && c.spec.Hidden {
			continue
		}
		if c.spec != nil || (c.unsupported == "" && !allUnsupported(c)) {
			subs = append(subs, c)
		}
	}
	if n == root {
		return subs // groups keep their documented order
	}
	slices.SortFunc(subs, func(a, b *node) int { return strings.Compare(a.name, b.name) })
	return subs
}

// nodeFlags builds a leaf's flag set to describe it.
func nodeFlags(n *node) []*Flag {
	if n.spec == nil {
		return nil
	}
	f := newFlagSet()
	if n.spec.Setup != nil {
		n.spec.Setup(f)
	}
	var s string
	var b bool
	var ss []string
	if len(n.spec.JSONFields) > 0 {
		short, tshort := "q", "t"
		if n.spec.JSONNoShorthand {
			short, tshort = "", ""
		}
		f.StringSlice(&ss, "json", "", nil, "Output JSON with the specified fields").ValueName = "fields"
		f.String(&s, "jq", short, "", "Filter JSON output using a jq expression").ValueName = "expression"
		f.String(&s, "template", tshort, "", "Format JSON output using a Go template; see \"gh help formatting\"")
	}
	if n.spec.WebFlag {
		f.Bool(&b, "web", "w", false, "Open in the browser (not supported in AgentFS)")
	}
	if n.spec.EditorFlag {
		f.Bool(&b, "editor", "e", false, "Use an editor (not supported in AgentFS)")
	}
	return f.flags
}

func inheritedFlags(n *node) []*Flag {
	var flags []*Flag
	var s string
	var b bool
	f := newFlagSet()
	flags = append(flags, f.Bool(&b, "help", "", false, "Show help for command"))
	if n.spec != nil && n.spec.RepoFlag {
		repo := f.String(&s, "repo", "R", "", "Select another repository using the [HOST/]OWNER/REPO format")
		repo.ValueName = "[HOST/]OWNER/REPO"
		flags = append(flags, repo)
	}
	return flags
}

// writeHelp prints gh-style help for a command.
func writeHelp(w io.Writer, n *node) error {
	var b strings.Builder
	switch {
	case n == root:
		b.WriteString("Work seamlessly with GitHub from the AgentFS shell. This gh is a native\n" +
			"implementation of a subset of GitHub CLI " + CompatibleVersion + "; it acts on mounted\n" +
			"repositories with credentials held by the host.\n\n")
	case n.spec != nil && n.spec.Long != "":
		b.WriteString(strings.TrimRight(n.spec.Long, "\n") + "\n\n")
	case n.short != "":
		b.WriteString(n.short + "\n\n")
	}
	fmt.Fprintf(&b, "USAGE\n  %s\n\n", useLine(n))
	if n.spec != nil && len(n.spec.Aliases) > 0 {
		b.WriteString("ALIASES\n")
		for _, a := range n.spec.Aliases {
			fmt.Fprintf(&b, "  %s %s\n", n.parent.path(), a)
		}
		b.WriteString("\n")
	}
	if subs := available(n); len(subs) > 0 {
		b.WriteString("AVAILABLE COMMANDS\n")
		width := 0
		for _, c := range subs {
			width = max(width, len(c.name)+1)
		}
		for _, c := range subs {
			fmt.Fprintf(&b, "  %-*s %s\n", width, c.name+":", c.short)
		}
		b.WriteString("\n")
	}
	if flags := nodeFlags(n); len(flags) > 0 {
		b.WriteString("FLAGS\n")
		b.WriteString(indent(dedent(flagUsages(flags)), "  "))
		b.WriteString("\n")
	}
	if n != root {
		b.WriteString("INHERITED FLAGS\n")
		b.WriteString(indent(dedent(flagUsages(inheritedFlags(n))), "  "))
		b.WriteString("\n")
	}
	if n.spec != nil && len(n.spec.JSONFields) > 0 {
		b.WriteString("JSON FIELDS\n")
		b.WriteString(indent(wrapList(sortedFields(n.spec.JSONFields), 78), "  "))
		b.WriteString("\n")
	}
	if n.spec != nil && n.spec.Example != "" {
		b.WriteString("EXAMPLES\n")
		b.WriteString(indent(strings.Trim(n.spec.Example, "\n")+"\n", "  "))
		b.WriteString("\n")
	}
	b.WriteString("LEARN MORE\n  Use `gh <command> <subcommand> --help` for more information about a command.\n")
	_, err := io.WriteString(w, b.String())
	return err
}

func wrapList(items []string, width int) string {
	var b strings.Builder
	line := ""
	for i, item := range items {
		piece := item
		if i < len(items)-1 {
			piece += ","
		}
		if line != "" && len(line)+1+len(piece) > width {
			b.WriteString(line + "\n")
			line = ""
		}
		if line != "" {
			line += " "
		}
		line += piece
	}
	if line != "" {
		b.WriteString(line + "\n")
	}
	return b.String()
}

func dedent(s string) string {
	lines := strings.Split(s, "\n")
	minIndent := -1
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		n := len(l) - len(strings.TrimLeft(l, " "))
		if minIndent < 0 || n < minIndent {
			minIndent = n
		}
	}
	if minIndent <= 0 {
		return s
	}
	for i, l := range lines {
		if len(l) >= minIndent {
			lines[i] = l[minIndent:]
		}
	}
	return strings.Join(lines, "\n")
}

func indent(s, prefix string) string {
	if strings.TrimSpace(s) == "" {
		return s
	}
	lines := strings.SplitAfter(s, "\n")
	for i, l := range lines {
		if l != "" {
			lines[i] = prefix + l
		}
	}
	return strings.Join(lines, "")
}

const formattingHelp = `By default, the result of gh commands is output in line-based plain text
format. Some commands support passing the --json flag, which converts the
output to JSON format. Once in JSON, the output can be further formatted
according to a required formatting string by adding either the --jq or
--template flag.

The --jq flag requires a jq expression and evaluates it with a sandboxed
copy of gojq: env and $ENV are empty, input, inputs, debug, stderr,
modules and local time zones are unavailable, and evaluation is bounded in
time, steps and memory.

The --template flag requires a Go template string. Besides the Go template
builtins, these functions are available: autocolor, color (both print
their text unchanged), contains, hasPrefix, hasSuffix, hyperlink (prints
its text), join, pluck, regexMatch, replace, tablerender, tablerow,
timeago, timefmt and truncate. Templates may not call themselves.
`
