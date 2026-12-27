package conformance

import "testing"

func TestLinuxCacheBashExport(t *testing.T) {
	for _, script := range []string{
		`x=old; x=prefix export x=changed 2>diag >missing/out; echo "$?/$x"; cat diag`,
		`x=old; export x=$(echo side >marker; echo changed) >missing/out; echo "$?/$x"; cat marker`,
		`set -e; export x=1 >missing/out; echo unreachable`,
		`set -e; if export x=1 >missing/out; then echo wrong; else echo "$?/$x"; fi; echo survived`,
		`x=old; x=prefix export x; echo "$x"`,
		`x=old; x=prefix export x=$x; echo "$x"`,
		`export bad=thing 1invalid another=ok; echo "$?/$bad/$another"`,
		`export 1A=2 "" ok=value; echo "$?/$ok"`,
		`export "bad name=value" ok='a b' 2>diag; echo "$?/$ok"; cat diag`,
		`export -p -- name=ok; echo "$?/$name"`,
		`export -- "-x"; echo "$?"`,
		"echo hello\nexport x=1 1bad; echo \"$?/$x\"",
		`f() { export 1bad; echo "$?"; }; f`,
		`f() { export x=1 >missing/out; echo "$?/$x"; }; f`,
		`f() { export x=1; }; f >missing/out; echo "$?/$x"`,
		"f() {\n cd missing\n absent_command\n printf '%d' bad\n}; f",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}

func TestLinuxCacheBashLocalFailures(t *testing.T) {
	for _, script := range []string{
		`local x=1; echo "$?/$x"`,
		`v=outer; f() { local v=inner 1bad a=ok; echo "$?/$v/$a"; }; f; echo "$v/$a"`,
		`f() { local 1x=oops "bad name" valid=value; echo "$?/$valid"; }; f`,
		`f() { local -- bad=1 1oops; echo "$?/$bad"; }; f`,
		`f() { local 1oops ok=1 2>diag; echo "$?/$ok"; }; f; cat diag`,
		`v=outer; f() { local v=inner >missing/out; echo "$?/$v"; }; f; echo "$v"`,
		`set -e; f() { local v=inner 1bad; echo unreachable; }; f; echo unreachable`,
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}
