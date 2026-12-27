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
