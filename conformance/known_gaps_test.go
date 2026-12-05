//go:build darwin || linux

package conformance

import (
	"os"
	"strings"
	"testing"
)

// knownGaps lists confirmed divergences from the reference utilities that
// AgentFS does not handle yet. Their cases stay in the suite as documentation
// and are skipped unless AGENTFS_KNOWN_GAPS=1. Delete an entry with its fix.
var knownGaps = map[string]string{
	"TestAdversarialGitIgnore":                                                   "virtual Git does not apply .gitignore to status or add",
	"TestAdversarialGitSequences/nested-new-directories":                         "status lists every untracked file instead of collapsing new directories",
	"TestAdversarialGitSequences/default-rename-detection":                       "diff does not detect renames",
	"TestAdversarialGitSequences/commit-message-cleanup":                         "commit stores the message without Git's whitespace cleanup",
	"TestAdversarialGitSequences/log-and-show-format":                            "log and show omit the Author and Date lines",
	"TestAdversarialCopyDevNull":                                                 "cp does not accept /dev/null as a source or destination",
	"TestAdversarialGNUGrepRecursiveDefaultOperand":                              "grep -r without a path prefixes names with ./",
	"TestAdversarialSearchRound2/rg_keeps_operand_spelling":                      "rg cleans repeated slashes in operand paths",
	"TestAdversarialSearchRound2/rg_list_keeps_operand_spelling":                 "rg cleans repeated slashes in operand paths",
	"TestAdversarialSearchRound2/tail_plus_offset":                               "tail does not accept the +N offset form",
	"TestAdversarialSearchRound2/tail_plus_offset_stdin":                         "tail does not accept the +N offset form",
	"TestAdversarialShellSyntaxRound2/braces_in_assignment":                      "literal braces in assignment values are rejected as brace expansion",
	"TestAdversarialShellSyntaxRound2/braces_in_export_assignment":               "literal braces in assignment values are rejected as brace expansion",
	"TestAdversarialShellSyntaxRound2/tilde_in_export_assignment":                "export operands do not get assignment tilde expansion",
	"TestAdversarialShellSyntaxRound2/export_operand_survives_prefix_assignment": "prefix assignments before export or set are mishandled",
	"TestAdversarialShellSyntaxRound2/prefix_assignment_before_export_persists":  "prefix assignments before export or set are mishandled",
	"TestAdversarialShellSyntaxRound2/prefix_assignment_before_set":              "prefix assignments before export or set are mishandled",
	"TestAdversarialShellSyntaxRound2/prefix_assignment_of_exported_name":        "prefix assignments before export or set are mishandled",
	"TestAdversarialShellSyntaxRound2/group_shares_input_offset":                 "commands in a redirected group do not share the input offset",
	"TestAdversarialShellSyntaxRound2/group_two_heads_share_offset":              "commands in a redirected group do not share the input offset",
}

// knownGap skips t when it or an enclosing test is listed in knownGaps.
func knownGap(t *testing.T) {
	t.Helper()
	if os.Getenv("AGENTFS_KNOWN_GAPS") == "1" {
		return
	}
	for name := t.Name(); ; {
		if reason, ok := knownGaps[name]; ok {
			t.Skipf("known gap: %s (set AGENTFS_KNOWN_GAPS=1 to run)", reason)
		}
		i := strings.LastIndexByte(name, '/')
		if i < 0 {
			return
		}
		name = name[:i]
	}
}
