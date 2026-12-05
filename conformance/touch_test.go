//go:build darwin || linux

package conformance

import (
	"runtime"
	"testing"
)

func TestTouch(t *testing.T) {
	for _, tc := range []struct{ name, script string }{
		{"empty files and preserved contents", "touch created second a.txt; cat a.txt created second; test -f second"},
		{"directory and option delimiter", "touch -- dir/ -name; test -d dir && test -f ./-name"},
		{"skip missing paths and parents", "touch -cc absent missing/child a.txt; test ! -e absent && test ! -e missing"},
		{"not a directory", "touch -c a.txt/child"},
		{"missing parent", "touch missing/child created; echo $?; test -f created"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			compareStatus(t, tc.script)
		})
	}
}

func TestTouchLongNoCreate(t *testing.T) {
	const script = "touch --no-create absent a.txt; test ! -e absent"
	reference := script
	if runtime.GOOS == "darwin" {
		reference = "touch -c absent a.txt; test ! -e absent"
	}
	runOracle(t, oracleCase{script: script, reference: reference, exactStatus: true})
}

func TestTouchUpdatesNewerAcrossSnapshots(t *testing.T) {
	runOracle(t, oracleCase{
		calls: []string{
			"touch first reference",
			"touch first dir; find first reference dir -maxdepth 0 -newer reference",
		},
		reference:   "touch first reference; /bin/sleep 0.05; touch first dir; find first reference dir -maxdepth 0 -newer reference",
		exactStatus: true,
	})
}
