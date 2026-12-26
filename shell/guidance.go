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

const gitDiffForm = "git diff [--cached|--staged] [--name-only|--name-status] [-z] [--diff-filter=STATUS...] [-U<N>] [--quiet|--exit-code] [-- PATH ...]"

var commandForms = map[string]string{
	"help":        "help [COMMAND|syntax]",
	"timeout":     "timeout [--] DURATION COMMAND [ARG...]",
	"pwd":         "pwd [-LP]",
	"cd":          "cd [-LP] [PATH|-]",
	"ls":          "ls [-1aAdl] [PATH ...]",
	"tree":        "tree [-ad] [-L DEPTH] [PATH ...]",
	"find":        "find [PATH ...] [EXPRESSION] (use -name, -type, -path, -not, -o, -prune, -print0, -exec or -delete)",
	"cat":         "cat [-n] [FILE ...]",
	"head":        "head [-n COUNT] [FILE ...]",
	"tail":        "tail [-n COUNT] [FILE ...]",
	"grep":        "grep [-F|-E] [-airnovclqHhwx] [-e PATTERN ...] [PATTERN] [FILE ...]",
	"rg":          "rg --help",
	"xargs":       "xargs [-0r] [-n MAX-ARGS | -I REPLACE] [--] [COMMAND [ARG ...]]",
	"nl":          "nl [-b STYLE] [-h STYLE] [-f STYLE] [-d CC] [-p] [-l COUNT] [-n ln|rn|rz] [-w WIDTH] [-s SEP] [-v START] [-i INCR] [FILE ...] (STYLE: a, t, n or pBRE)",
	"cut":         "cut (-b LIST|-c LIST|-f LIST) [-d DELIM] [-s] [--complement] [--output-delimiter=STRING] [-z] [FILE ...]",
	"diff":        "diff [-aqsN] [-u|-U N] [-L LABEL ...] [--strip-trailing-cr] [--] FILE1 FILE2",
	"wc":          "wc [-lwcm] [FILE ...]",
	"sort":        "sort [-rnu] [FILE ...]",
	"uniq":        "uniq [-cdu] [FILE]",
	"echo":        "echo [-neE] [TEXT ...]",
	"true":        "true",
	"false":       "false",
	"test":        "test [EXPRESSION]",
	"[":           "[ [EXPRESSION] ]",
	"printf":      "printf FORMAT [ARG ...]",
	"read":        "read [-r] [--] [NAME ...]",
	"local":       "local [--] [NAME[=VALUE] ...]",
	"mkdir":       "mkdir [-p] PATH ...",
	"touch":       "touch [-c|--no-create] [--] FILE ...",
	"tee":         "tee [-a|--append] [--] [FILE ...]",
	"seq":         "seq [-w] [-s SEP] [FIRST [INCR]] LAST (integer operands)",
	"rm":          "rm [-frR] PATH ...",
	"cp":          "cp [-frR] SOURCE ... DEST",
	"mv":          "mv [-f] SOURCE ... DEST",
	"sed":         "sed [-nEi] [-e SCRIPT ...] [SCRIPT] [FILE ...] (p, d, or s/OLD/NEW/g)",
	"gofmt":       "gofmt [-l] [-w] [-d] [--] [FILE|DIRECTORY ...]",
	"apply_patch": "apply_patch < PATCH_FILE",
	"git":         "git <status|diff|log|show|branch|tag|checkout|switch|add|commit|push> [ARG ...]\n" + gitDiffForm,
	"exit":        "exit [STATUS]",
	"set":         "set [-eu] [+eu] [-o errexit|nounset|pipefail] [+o OPTION] [--]",
	"export":      "export [NAME[=VALUE] ...]",
	":":           ": [ARG ...]",
	"break":       "break [N]",
	"continue":    "continue [N]",
	"return":      "return [STATUS]",
	".":           ". FILE [ARG ...]",
	"source":      "source FILE [ARG ...]",
}

func (e *Engine) help(_ context.Context, c *Call) error {
	switch len(c.Args) {
	case 0:
		return writeText(c.Stdout, strings.Join(slices.Sorted(maps.Keys(e.Commands)), " ")+"\n")
	case 1:
		name := c.Args[0]
		if name == "syntax" {
			steps := e.MaxSteps
			if steps <= 0 {
				steps = defaultMaxSteps
			}
			duration := e.MaxDuration
			if duration <= 0 {
				duration = defaultMaxDuration
			}
			return writeText(c.Stdout, fmt.Sprintf(
				"for NAME [in WORD ...]; do COMMANDS; done\n"+
					"while COMMANDS; do COMMANDS; done (until also supported)\n"+
					"if COMMANDS; then COMMANDS; [elif COMMANDS; then COMMANDS;] [else COMMANDS;] fi\n"+
					"case WORD in PATTERN) COMMANDS;; esac\n"+
					"[[ EXPRESSION ]] tests values, virtual paths, glob patterns or extended regular expressions.\n"+
					"NAME() { COMMANDS; } defines a session function with its own positional arguments.\n"+
					"$(COMMANDS) substitutes stdout with trailing newlines removed.\n"+
					"$((EXPR)) expands an integer expression. ${NAME:-WORD} gives a default, and ${#NAME} gives the value's length.\n"+
					"Each script has a shared limit of %d steps, %s and %d evaluator levels.\n", steps, duration, maxEvaluatorDepth))
		}
		if _, ok := e.Commands[name]; !ok {
			return fmt.Errorf("unknown command %q (%s)", name, e.commandHint(name))
		}
		if form := e.form(name); form != "" {
			return writeText(c.Stdout, form+"\n")
		}
		return writeText(c.Stdout, name+" is registered by the host\n")
	default:
		return usageErrorf("expected at most one command name")
	}
}

// form returns the synopsis of a built-in or host-registered command.
func (e *Engine) form(name string) string {
	if form, ok := commandForms[name]; ok {
		return form
	}
	return e.Forms[name]
}

func (e *Engine) commandHint(name string) string {
	switch name {
	case "awk":
		return "use grep to select lines or cut to extract fields"
	}
	if _, ok := e.Commands["help"]; ok {
		return "use help to list available commands"
	}
	return "available commands: " + strings.Join(slices.Sorted(maps.Keys(e.Commands)), " ")
}
