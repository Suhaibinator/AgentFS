package conformance

import (
	"os"
	"testing"
)

func TestLinuxCacheRedirectPermissions(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("redirection permission oracle requires a non-root user")
	}
	for _, script := range []string{
		"cat <readonly", "wc -c <readonly",
		"echo new >readonly", "echo new >>readonly", ": >readonly", ": >>readonly",
		"echo new >a.txt >readonly", "echo new >readonly >a.txt",
		"echo new 2>diag >readonly; cat diag", "echo new >'read only' || cat 'read only'",
		"{ echo new; } >>readonly", "cat <a.txt >readonly", "echo new 2>readonly",
		"echo new >wide; echo more >>wide; cat <wide",
		"{ cp -f b.txt readonly; echo more >readonly; cat; } <readonly",
		"{ echo new >readonly || cat; } <readonly",
		"cat <''", "echo new >''",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script, files: []extraFile{
				{name: "readonly", mode: 0444, data: "old\n"},
				{name: "read only", mode: 0444, data: "old\n"},
				{name: "wide", mode: 0666, data: "old\n"},
			}})
		})
	}
}

func TestLinuxCacheRedirectInput(t *testing.T) {
	for _, script := range []string{
		"echo old >f; { echo new >f; cat; } <f",
		"{ echo new >a.txt; cat; cat; } <a.txt",
		"{ head -n 1; printf '123456new\\n' >a.txt; cat; } <a.txt",
		"{ read line; echo \"$line\"; : >a.txt; cat; printf '123456more\\n' >>a.txt; cat; } <a.txt",
		"{ cat; echo more >>a.txt; cat; } <a.txt",
		"{ head -n 1 - -; echo more >>a.txt; cat; } <a.txt",
		"{ echo new >a.txt; wc; } <a.txt",
		"{ echo side >a.txt <b.txt; cat; } <a.txt",
		"{ { echo inner >a.txt; cat; } <a.txt; cat; } <a.txt",
		"{ { echo inner >a.txt; cat; } <b.txt; cat; } <a.txt",
		"f() { echo func >a.txt; }; { f; cat; } <a.txt",
		"{ echo sub >a.txt | cat; cat; } <a.txt",
		"{ result=$(echo sub >a.txt); cat; } <a.txt",
		"{ echo pipe | cat >a.txt; cat; } <a.txt",
		"{ cd dir; echo new >../a.txt; cat; } <a.txt",
		"{ echo new >a.txt; cat; } <dir/link",
		"{ : >a.txt <missing; cat; } <a.txt",
		"{ cat <a.txt >a.txt; cat; } <a.txt",
		"{ cat >a.txt <b.txt; cat; } <a.txt",
		"{ cat <b.txt <a.txt; cat; } <a.txt",
		"{ touch a.txt; echo new >a.txt; cat; } <a.txt",
		"{ rm a.txt; echo replacement >a.txt; cat; } <a.txt",
		"{ mv a.txt old; echo replacement >a.txt; cat; } <a.txt",
		"{ mv a.txt old; echo updated >old; cat; } <a.txt",
		"{ mv dir moved; echo updated >moved/a.txt; cat; } <dir/a.txt",
		"{ mv b.txt a.txt; echo replacement >a.txt; cat; } <a.txt",
		"{ cp b.txt a.txt; cat; } <a.txt",
		"{ head -n 1; cp -f b.txt a.txt; cat; } <a.txt",
		"{ sed -i 's/alpha/other/g' a.txt; echo replacement >a.txt; cat; } <a.txt",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script, links: true})
		})
	}
}
