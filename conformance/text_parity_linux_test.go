package conformance

import "testing"

func TestLinuxCacheLocaleClasses(t *testing.T) {
	for _, script := range []string{
		"grep -n '^[[:space:]]$' spaces",
		"grep -n '^[[:blank:]]$' spaces",
		"grep -n '^\\s$' spaces",
		"grep -n '^\\S$' spaces",
		"grep -on '[^[:space:]]' spaces",
		"grep -E '[[:space:]]+' spaces",
		"sed 's/[[:space:]]/S/g' spaces",
		"sed 's/[[:blank:]]/B/g' spaces",
		"sed 's/\\s/S/g' spaces",
		"LC_ALL=C grep -n '^[[:space:]]$' spaces",
		"LC_ALL=C grep -n '^\\s$' spaces",
		"LC_ALL=C sed 's/[[:space:]]/S/g' spaces",
	} {
		t.Run(script, func(t *testing.T) {
			// Include non-breaking spaces and next-line, which glibc does
			// not classify as whitespace in C.UTF-8.
			runOracle(t, oracleCase{linuxMatrix: true, utf8: true, script: script, files: []extraFile{{
				name: "spaces", data: " \n\t\n\v\n\f\n\r\n\u0085\n\u00a0\n\u1680\n\u2003\n\u2007\n\u2009\n\u2028\n\u2029\n\u202f\n\u205f\n\u2060\n\u3000\n",
			}}})
		})
	}
}

func TestLinuxCacheSedPatternSpace(t *testing.T) {
	for _, script := range []string{
		`printf 'x\n' | sed 's/x/\n/;s/./X/'`,
		`printf 'x\n' | sed -E 's/x/a\nb/;s/a.b/X/'`,
		`printf 'x\n' | sed -e 's/x/a\nb/' -e 's/./X/g'`,
		`sed -n 's/alpha/a\nb/;/^a.b$/p' a.txt`,
		`sed -i 's/alpha/a\nb/;s/^a.b$/changed/' a.txt; cat a.txt`,
		`LC_ALL=C.UTF-8 sed 's/alpha/é\nç/;s/^...$/changed/' a.txt`,
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}

func TestLinuxCacheRipgrepWordLineOrder(t *testing.T) {
	for _, script := range []string{
		`rg -xw alpha lines`, `rg -wx alpha lines`,
		`rg -x --word-regexp alpha lines`, `rg -w --line-regexp alpha lines`,
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script, files: []extraFile{{name: "lines", data: "alpha beta\nalpha\nalphabet\n"}}})
		})
	}
}
