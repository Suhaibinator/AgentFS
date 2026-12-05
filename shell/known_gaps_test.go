package shell

import (
	"os"
	"testing"
)

// knownGaps lists confirmed divergences that AgentFS does not handle yet.
// Their tests are skipped unless AGENTFS_KNOWN_GAPS=1. Delete an entry with
// its fix.
var knownGaps = map[string]string{
	"TestAdversarialApplyPatchNestedHeaders": "apply_patch rejects stacked @@ context headers",
}

func knownGap(t *testing.T) {
	t.Helper()
	if reason, ok := knownGaps[t.Name()]; ok && os.Getenv("AGENTFS_KNOWN_GAPS") != "1" {
		t.Skipf("known gap: %s (set AGENTFS_KNOWN_GAPS=1 to run)", reason)
	}
}
