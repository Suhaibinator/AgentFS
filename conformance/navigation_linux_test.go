package conformance

import "testing"

func TestLinuxCacheLocalPwdAndCdDash(t *testing.T) {
	for _, declaration := range []string{"local PWD", "local PWD="} {
		t.Run(declaration, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, calls: []string{
				`base=$PWD; OLDPWD=old; echo keep >dir/private; f() { ` + declaration + `; cd dir; }; f`,
				`echo "${OLDPWD-unset}"; cd - >/dev/null 2>&1 && rm -f private; echo "$?"; cd "$base"; cat dir/private`,
			}})
		})
	}
}

func TestLinuxCacheEmptyCdAfterMove(t *testing.T) {
	const move = `base=$PWD; mkdir spot; cd spot; mv ../spot ../moved; `
	for _, command := range []string{
		`cd ""`, `empty=; cd -L "$empty"`, `HOME= cd`, `OLDPWD= cd -`,
		`cd .`, `pwd -P; cd ""`,
		`CDPATH=missing cd ""`, `CDPATH=:missing cd ""`, `HOME= CDPATH='~' cd ""`,
		`mkdir ../spot; cd ""`, `mkdir ../spot; cd -P ""`, `touch ../spot; cd ""`,
	} {
		t.Run(command, func(t *testing.T) {
			// The final tree shows whether the write ran and which directory
			// received it when the original name was recreated.
			script := move + command + ` && echo staged >changed; echo "$?/$PWD/$OLDPWD"; pwd -P; cd "$base"`
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}
