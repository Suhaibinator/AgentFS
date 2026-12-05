//go:build darwin || linux

package conformance

import "testing"

// Guards: these agree under either model.
func TestAdversarialCLocaleGuards(t *testing.T) {
	files := []extraFile{{"u.txt", "é\nÉ\nab\nü x\n", 0o644}, {"ö.txt", "x\n", 0o644}}
	for _, script := range []string{
		`wc -c u.txt | sed 's/ //g'`,
		`sort u.txt`,
		`cat ö.txt`,
		`rg -c '^.$' u.txt`,
		`grep -w é u.txt; echo $?`,
		`head -n 1 u.txt | wc -c | sed 's/ //g'`,
	} {
		t.Run(script, func(t *testing.T) { compareFiles(t, script, files...) })
	}
}
