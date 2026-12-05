//go:build darwin || linux

package conformance

import "testing"

func TestShellUtilityWorkflow(t *testing.T) {
	compareStatus(t, `touch values.txt
for i in $(seq 1 3); do echo "value=$i repeated=$i" >>values.txt; done
grep -ohE '[[:digit:]]+' values.txt | wc -l | sed 's/^ *//'`)
}
