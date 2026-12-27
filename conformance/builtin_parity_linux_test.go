package conformance

import "testing"

func TestLinuxCacheLocalAndRead(t *testing.T) {
	for _, script := range []string{
		`v=outer; f() { local v; echo "<$v>"; }; v=prefix f; f; echo "<$v>"`,
		`v=outer; f() { v=changed; local v; echo "<$v>"; }; v=prefix f; echo "<$v>"`,
		`v=outer; f() { local v=new; local v; echo "<$v>"; }; v=prefix f; echo "<$v>"`,
		`v=outer; g() { local v; echo "g=<$v>"; }; f() { g; local v; echo "f=<$v>"; }; v=prefix f; echo "<$v>"`,
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
	for _, locale := range []string{"C", "C.UTF-8"} {
		for _, script := range []string{
			"IFS=é read -r a b <<'EOF'\nÂé©\nEOF\nprintf '<%s><%s>' \"$a\" \"$b\"",
			"IFS=é read -r a b c <<'EOF'\nÆéé三é©\nEOF\nprintf '<%s><%s><%s>' \"$a\" \"$b\" \"$c\"",
			"IFS='界 ' read -r a b <<'EOF'\n  a 界  b 界 c   \nEOF\nprintf '<%s><%s>' \"$a\" \"$b\"",
			"IFS=é read a b <<'EOF'\nÂ\\éaé©\nEOF\nprintf '<%s><%s>' \"$a\" \"$b\"",
			"IFS=':é' read -r a b c <<'EOF'\n:éxyz\nEOF\nprintf '<%s><%s><%s>' \"$a\" \"$b\" \"$c\"",
			"IFS=' é' read a b <<'EOF'\nfirstésecond third\\ \nEOF\nprintf '<%s><%s>' \"$a\" \"$b\"",
			"while read a; do printf '<%s>' \"$a\"; done <<'EOF'\none\\ \none two\\ \none two\\\t\\ \nEOF",
		} {
			t.Run(locale+"/"+script, func(t *testing.T) {
				runOracle(t, oracleCase{linuxMatrix: true, utf8: locale == "C.UTF-8", script: script})
			})
		}
	}
}

func TestLinuxCacheConditionalIntegers(t *testing.T) {
	for _, script := range []string{
		`[[ 010 -eq 8 ]]`, `[[ -010 -eq -8 ]]`, `[[ +010 -eq 8 ]]`,
		`[[ " - 010 " -eq -8 && "+ - 0x10" -eq -16 && "- - 2#10" -eq 2 ]]`,
		`[[ 0xff -eq 255 ]]`, `[[ 2#101 -eq 5 ]]`, `[[ 10#010 -eq 10 ]]`,
		`[[ 64#_ -eq 63 ]]`, `[[ 0x -eq 0 ]]`, `[[ 18446744073709551615 -eq -1 ]]`,
		`[[ 010 -gt 7 && 010 -lt 9 && 010 -le 8 && 010 -ge 8 && 010 -ne 10 ]]`,
		`n=010; [[ n -eq 8 && $n -eq 8 && 8 -eq "$n" ]]`,
		`[[ "$unset" -eq 0 && unset -eq 0 && '' -eq 0 ]]`,
		`[ 010 -eq 10 ] && test 010 -eq 10 && [[ 010 -eq 8 ]]`,
		`[[ 09 -eq 9 ]]`, `[[ +09 -eq 9 ]]`, `[[ 1 -ne 08 ]]`, `[[ 2#2 -eq 0 ]]`,
		`[[ 65#x -eq 0 ]]`, `[[ 2# -eq 0 ]]`, `[[ 0#1 -eq 0 ]]`,
		`[[ 08#10 -eq 0 ]]`, `[[ 0xff#10 -eq 0 ]]`, `[[ "+" -eq 0 ]]`,
		`[[ ! 09 -eq 0 ]]`, `[[ 09 -eq 9 || fallback ]]`, "echo previous\n[[ 09 -ne 1 ]]",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}

func TestLinuxCacheArithmeticShifts(t *testing.T) {
	for _, script := range []string{
		`echo $((128 >> 65))`,
		`n=' - 010 '; echo $((n >> 65)) $((0x << 65)) $((1 + 0X))`,
		`data=abcdef; echo "${data:0x:2}"`,
		`echo $((7 << 64)) $((7 << 65)) $((7 << 129))`,
		`echo $((-128 >> 65)) $((-128 >> -1)) $((1 << -1))`,
		`echo $((128 >> -63)) $((5 << -64)) $((5 << -127))`,
		`k=65; echo $((128 >> k)) $((128 >> $k)) $((128 >> (k + 1)))`,
		`echo $((1 << (1 << 70))) $((1024 >> 65 >> 66)) $((2 << 65 + 1))`,
		`set -u; echo $((0 && (128 >> missing))) $((1 || (2 << (1/0))))`,
		`k=64; for i in 1 2 3; do echo $((8 >> (k+i))); done`,
		`data=abcdef; echo "${data:8 >> 66:2}"`,
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}
