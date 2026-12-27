//go:build darwin || linux

package conformance

import (
	"runtime"
	"testing"
)

func TestTee(t *testing.T) {
	for _, script := range []string{
		`printf 'raw\000bytes' | tee`,
		`printf 'v1\n' | tee 'two words' a.txt bin/exe | sed 's/v1/v2/'; cat a.txt`,
		`tee a.txt <a.txt; cat a.txt`,
		`tee -a a.txt <b.txt; cat a.txt`,
		`echo saved | tee dir missing/out valid`,
		`tee a.txt <empty; tee -a b.txt <empty`,
	} {
		t.Run(script, func(t *testing.T) { compareStatus(t, script) })
	}
	if runtime.GOOS == "linux" {
		for _, script := range []string{
			`printf 'v1\n' | tee 'two words' a.txt bin/exe | wc -l; cat a.txt`,
			`printf 'data' | tee --append a.txt ./a.txt b.txt; cat a.txt`,
			`tee -- - -a /dev/null <a.txt; cat ./- ./-a`,
			`printf test | tee dir partial missing/nested`,
			`printf test | tee readonly writable`,
			`printf test | tee '' missing/ a.txt/`,
			`echo X | tee -a a.txt >>./a.txt; cat a.txt`,
			`echo X | tee -a a.txt >a.txt; cat a.txt`,
			`{ echo first; echo X | tee -a a.txt; echo last; } >>a.txt; cat a.txt`,
			`seq 1 20000 | tee a.txt b.txt | { read -r line; mv a.txt saved; echo secret >a.txt; cat >/dev/null; }; head -n 1 a.txt; wc -l saved b.txt`,
			`{ seq 1 20000 | tee -a a.txt | { read -r line; mv a.txt moved; echo new >a.txt; cat >/dev/null; }; wc -c; } <a.txt; wc -c moved a.txt`,
		} {
			t.Run(script, func(t *testing.T) {
				runOracle(t, oracleCase{script: script, linuxMatrix: true, prime: true,
					files: []extraFile{{name: "readonly", data: "kept", mode: 0444}}})
			})
		}
	}
}
