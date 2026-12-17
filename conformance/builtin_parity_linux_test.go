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
		} {
			t.Run(locale+"/"+script, func(t *testing.T) {
				runOracle(t, oracleCase{linuxMatrix: true, utf8: locale == "C.UTF-8", script: script})
			})
		}
	}
}
