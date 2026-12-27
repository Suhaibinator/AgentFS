package conformance

import "testing"

func TestLinuxCacheLocalPwdAndCdDash(t *testing.T) {
	t.Run("same shell", func(t *testing.T) {
		runOracle(t, oracleCase{linuxMatrix: true, script: `base=$PWD; echo keep >dir/private; f() { local PWD; cd dir; }; f; cd - >/dev/null 2>&1 && rm -f private; cd "$base"; cat dir/private`})
	})
	for _, declaration := range []string{"local PWD", "local PWD="} {
		t.Run(declaration, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, calls: []string{
				`base=$PWD; OLDPWD=old; echo keep >dir/private; f() { ` + declaration + `; cd dir; }; f`,
				`echo "${OLDPWD-unset}"; cd - >/dev/null 2>&1 && rm -f private; echo "$?"; cd "$base"; cat dir/private`,
			}})
		})
	}
}

func TestLinuxCacheLocalPwdShadowsFunctionPrefix(t *testing.T) {
	for _, declaration := range []string{
		"PWD=dir local PWD", "local PWD; PWD=dir local PWD",
		"local PWD", "local PWD=dir", "PWD=dir local other",
	} {
		t.Run(declaration, func(t *testing.T) {
			// A prefix on local can hide the function prefix from g.
			// Check both OLDPWD and whether the guarded write ran.
			script := `mkdir dir/dir; g() { local PWD; cd dir; }; f() { ` + declaration +
				`; g; }; PWD=dir f; echo "${OLDPWD-unset}"; cd -- - >/dev/null 2>&1 && echo changed >here; echo "$?"; pwd`
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
	runOracle(t, oracleCase{linuxMatrix: true, script: `v=outside; g() { local v; echo "${v-unset}"; }; h() { v=tmp local v; g; echo "$v"; }; f() { h; g; echo "$v"; }; v=prefix f; echo "$v"`})
}

func TestLinuxCacheCdDashAfterOptions(t *testing.T) {
	for _, command := range []string{`cd -- -`, `cd -P -- -`, `cd -- ./-`} {
		t.Run(command, func(t *testing.T) {
			script := `mkdir dir/-; echo keep >dir/-/private; cd dir; ` + command +
				` && rm -f private; echo "$?/$PWD/$OLDPWD"; pwd`
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
	runOracle(t, oracleCase{linuxMatrix: true, script: `mkdir -- -; cd -- -`})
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

func TestLinuxCachePhysicalCdAfterMove(t *testing.T) {
	const move = `base=$PWD; mkdir -p a/spot/sub a/child b/child; cd a/spot; mv ../spot ../../b; `
	for _, command := range []string{
		`touch ../../a/spot; cd -P .`,
		`touch ../../a/spot; cd -P ..`,
		`touch ../../a/spot; cd -P ./../child`,
		`touch ../../a/spot; cd -P sub/..`,
		`touch ../../a/spot; CDPATH=. cd -P ""`,
		`cd -P ..`,
		`mkdir ../../a/spot; cd -P sub/..`,
	} {
		t.Run(command, func(t *testing.T) {
			// The actual directory and the directory named by PWD can
			// differ. Compare the destinations of both writes.
			script := move + command + ` && echo physical >here && echo logical >"$PWD/note"; echo "$?/$PWD/$OLDPWD"; pwd -P; cd "$base"`
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}

func TestLinuxCacheCdFailureAfterMove(t *testing.T) {
	const move = `base=$PWD; mkdir spot; cd spot; mv ../spot ../moved; `
	for _, command := range []string{
		`touch ../spot; cd missing`,
		`touch ../spot; cd -P missing`,
		`touch blocked; cd blocked`,
		`mkdir ../spot; touch ../spot/blocked; cd blocked/child`,
		`touch ../spot; mkdir child; cd child`,
	} {
		t.Run(command, func(t *testing.T) {
			script := move + command + ` && echo ok >note; echo "$?/$PWD/$OLDPWD"; cd "$base"`
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
	runOracle(t, oracleCase{linuxMatrix: true, script: `cd a.txt/child`})
}
