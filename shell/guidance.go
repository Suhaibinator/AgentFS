package shell

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// Only command-line usage errors receive a synopsis. File and provider errors
// keep their original diagnostics.
type usageError struct{ message string }

func (err usageError) Error() string { return err.message }

func usageErrorf(format string, args ...any) error {
	return usageError{message: fmt.Sprintf(format, args...)}
}

var commandForms = map[string]string{
	"help":        "help [COMMAND]",
	"pwd":         "pwd [-LP]",
	"cd":          "cd [-LP] [PATH|-]",
	"ls":          "ls [-1aAdl] [PATH ...]",
	"tree":        "tree [-ad] [-L DEPTH] [PATH ...]",
	"find":        "find [PATH ...] [-name PATTERN] [-type d|f|l] [-mindepth DEPTH] [-maxdepth DEPTH] [-print]",
	"cat":         "cat [-n] [FILE ...]",
	"head":        "head [-n COUNT] [FILE ...]",
	"tail":        "tail [-n COUNT] [FILE ...]",
	"grep":        "grep [-F|-E] [-airnvclqHhwx] [-e PATTERN ...] [PATTERN] [FILE ...]",
	"rg":          "rg --help",
	"wc":          "wc [-lwcm] [FILE ...]",
	"sort":        "sort [-rnu] [FILE ...]",
	"uniq":        "uniq [-cdu] [FILE]",
	"echo":        "echo [-neE] [TEXT ...]",
	"true":        "true",
	"false":       "false",
	"mkdir":       "mkdir [-p] PATH ...",
	"rm":          "rm [-frR] PATH ...",
	"cp":          "cp [-frR] SOURCE ... DEST",
	"mv":          "mv [-f] SOURCE ... DEST",
	"sed":         "sed [-nEi] [-e SCRIPT ...] [SCRIPT] [FILE ...] (p, d, or s/OLD/NEW/g)",
	"apply_patch": "apply_patch < PATCH_FILE",
	"git":         "git <status|diff|log|show|branch|checkout|add|commit|push> [ARG ...]",
	"exit":        "exit [STATUS]",
	"set":         "set [-eu] [+eu] [-o errexit|nounset|pipefail] [+o OPTION]",
	"export":      "export [NAME[=VALUE] ...]",
}

func (e *Engine) help(_ context.Context, c *Call) error {
	switch len(c.Args) {
	case 0:
		return writeText(c.Stdout, strings.Join(slices.Sorted(maps.Keys(e.Commands)), " ")+"\n")
	case 1:
		name := c.Args[0]
		if _, ok := e.Commands[name]; !ok {
			return fmt.Errorf("unknown command %q (%s)", name, e.commandHint(name))
		}
		if form, ok := commandForms[name]; ok {
			return writeText(c.Stdout, form+"\n")
		}
		return writeText(c.Stdout, name+" is registered by the host\n")
	default:
		return usageErrorf("expected at most one command name")
	}
}

func (e *Engine) commandHint(name string) string {
	switch name {
	case "xargs":
		return "use explicit path arguments, or a pipeline for commands that read standard input"
	case "awk":
		return "use grep to select lines or sed -E to extract fields"
	case "cut":
		return "use sed -E with a capture group to extract a field"
	case "diff":
		return "use git diff for repository changes or cat to inspect each file"
	}
	if _, ok := e.Commands["help"]; ok {
		return "use help to list available commands"
	}
	return "available commands: " + strings.Join(slices.Sorted(maps.Keys(e.Commands)), " ")
}
