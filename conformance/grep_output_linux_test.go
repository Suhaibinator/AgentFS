package conformance

import "testing"

// GNU grep rejects an input that is also stdout when printing matches.
// A failed input leaves stdin untouched and does not hide later operands.
func TestLinuxCacheGrepOpenOutput(t *testing.T) {
	for _, script := range []string{
		"grep alpha a.txt >>a.txt",
		"grep alpha a.txt >a.txt",
		"grep alpha dir/link >>a.txt",
		"grep alpha <a.txt >>a.txt",
		"grep alpha - <a.txt >>a.txt",
		"{ grep alpha >>a.txt; wc -c; } <a.txt",
		"grep alpha a.txt dir/a.txt >>a.txt",
		"grep -s alpha a.txt >>a.txt",
		"grep -q alpha a.txt >>a.txt",
		"grep -c alpha a.txt >>a.txt",
		"grep -l alpha a.txt >>a.txt",
		"grep -L absent a.txt >>a.txt",
		"grep -m1 alpha a.txt >>a.txt",
		"grep -m2 alpha a.txt >>a.txt",
		"grep -m -1 alpha a.txt >>a.txt",
		"mkdir scan; cd scan; echo foo >a; grep -r foo . >results",
		"mkdir scan; cd scan; echo foo >results; grep -r foo >>results",
		"mkdir scan; cd scan; echo foo >results; grep -rc foo . >>results",
		"{ echo first; mv report moved; echo replacement >report; grep first moved report; } >report",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, links: true, script: script})
		})
	}
}
