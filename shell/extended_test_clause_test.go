package shell

import "testing"

func TestExtendedConditionDoesNotAssignRematchOrReadHostFiles(t *testing.T) {
	status, stdout, stderr := runScript(t, syntaxWorkspace(t), `
BASH_REMATCH=existing
[[ abc =~ ^a(b)c$ ]] && echo "$BASH_REMATCH"
[[ -e /bin/sh ]] && echo host
[[ ! -e /bin/sh && -f ./a.txt ]]
`)
	if status != 0 || stdout != "existing\n" || stderr != "" {
		t.Fatalf("status=%d stdout=%q stderr=%q", status, stdout, stderr)
	}
}
