//go:build darwin || linux

package conformance

import (
	"runtime"
	"testing"
)

func TestDiffFiles(t *testing.T) {
	for _, script := range []string{
		"diff a.txt a.txt",
		"diff empty a.txt",
		"diff a.txt empty",
		"diff -q a.txt 'two words'",
		"echo first > old; echo second > new; diff old new",
		"sed 's/beta/updated/' a.txt | diff a.txt -",
		"cat a.txt | diff - a.txt",
	} {
		t.Run(script, func(t *testing.T) { compareStatus(t, script) })
	}
}

func TestLinuxCacheDiff(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("GNU diff diagnostics, labels and options")
	}
	for _, script := range []string{
		"diff a.txt b.txt",
		"diff -s a.txt dir/link",
		"diff -L old -L new -u a.txt b.txt",
		"diff --unified=0 --label='old version' --label 'new version' empty a.txt",
		"diff -U 0 -Lold -Lnew b.txt /dev/null",
		"diff -U1 -Lold -Lnew before after",
		"diff --unified -Lold -Lnew before after",
		"diff --brief -Lbefore -Lafter binfile empty",
		"diff -u binfile empty",
		"diff -auLold -Lnew binfile empty",
		"diff --text empty binfile",
		"diff -N -u -Lold -Lnew missing a.txt",
		"diff --new-file a.txt missing",
		"diff -N missing absent",
		"diff '' a.txt",
		"diff -N '' a.txt",
		"diff --strip-trailing-cr --report-identical-files crlf a.txt",
		"printf 'beta\\ngamma' | diff -qs - b.txt",
		"diff - - <a.txt",
		"{ diff - -; cat; } <a.txt",
		"{ diff - absent; cat; } <a.txt",
		"echo one >./-file; diff -L left -L right -u -- -file a.txt",
		"diff missing dir/dangling",
		"cp a.txt saved; sed -i 's/beta/updated/' a.txt; diff -u -Lold -Lnew saved a.txt",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, links: true, files: []extraFile{
				{name: "binfile", data: "a\x00b\n"},
				{name: "crlf", data: "alpha\r\nbeta\r\nalpha\r\n"},
				{name: "before", data: "first\n1\n2\n3\n4\nlast\n"},
				{name: "after", data: "changed\n1\n2\n3\n4\nupdated\n"},
			}})
		})
	}
	runOracle(t, oracleCase{linuxMatrix: true, script: "diff -N a.txt b.txt", denied: "a.txt"})
}
