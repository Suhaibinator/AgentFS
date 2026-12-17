package conformance

import "testing"

func TestLinuxCacheBashAssignments(t *testing.T) {
	for _, script := range []string{
		`v=old; v=new >"$v"; echo "$v"; ls -1`,
		`v=old; v=new >missing/out; echo "$v"`,
		`v=old; v=new echo "$v" >"$v"; echo "$v"; cat old`,
		`v=old; v=new true >missing/out; echo "$v"`,
		`export X=1 >missing/out; echo survived; echo "$X"`,
		`a=x b=$a c=$(echo "$b"); echo "$a/$b/$c"`,
		`f() { echo "<$a>/<$b>"; }; a=$b f "${b:=arg}"; echo "<$a>/<$b>"`,
		`f() { echo "<$a>/<$b>"; }; a=$b b=$a f "${b:=arg}"; echo "<$a>/<$b>"`,
		`f() { echo "$a/$b"; }; a=outer; a=tmp b=$(echo "$a") f; echo "$a/$b"`,
		`set -e; if v=$(false; echo yes); then echo "$v"; else echo wrong; fi`,
		`set -e; v=$(false; echo yes); echo "$v"`,
		`set -e; v=$(false); echo unreachable`,
		`set -e; echo "$(false; echo yes)"; echo done`,
		`set -e; v=$(set -e; false; echo unreachable); echo unreachable`,
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script})
		})
	}
}
