//go:build darwin || linux

package conformance

import "testing"

func TestShellDefaultBudgetAllowsLargeLoops(t *testing.T) {
	compareStatus(t, `items='a b c d e f g h i j k l m n o p q r s t'
for outer in $items; do
  for middle in $items; do
    for item in $items; do :; done
  done
done
echo done`)
}
