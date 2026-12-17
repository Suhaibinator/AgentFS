package conformance

import "testing"

func TestLinuxCachePrintfConversions(t *testing.T) {
	for _, script := range []string{
		`printf '<%05b>' x`, `printf '%05s|%05c|%05d' x xyz 3`, `printf '%05.2b|%-05s|%05.2s' abc abc abc`,
		`printf '%c:%c:%c' xyz ''`, `printf '%05c' ''`, `printf '%05b' 'a\cend'`,
		`printf '%d' 9223372036854775808`, `printf '%i' -9223372036854775809`,
		`printf '%d' 9999999999999999999999999999`, `printf '%u' 18446744073709551616`,
		`printf '%u' -18446744073709551616`, `printf '[%#x]' -18446744073709551615`,
		`printf '%d:%d' 9223372036854775807 -9223372036854775808`,
		`printf '%u:%d:%d' 0b101 0X20 010`, `printf '%d' 0x8000000000000000`,
		`printf '%d %s' 4oops next`, `printf '%d' 0108 09 -09 ' 09'`,
		`printf '%i' 0xGG 0x1aZ 0x 0X`, `printf '%u' -3.4`, `printf '%d' '  5 ' foo ''`,
		`printf '%d' 9223372036854775808bad`, `printf '%d' 9999999999999999999999x`,
		"echo first\nprintf '%d' 9999999999999999999999999",
		`printf '%d' 4oops 99999999999999999999999999`,
		`printf '%d' "'é"`,
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
	runOracle(t, oracleCase{linuxMatrix: true, utf8: true, script: `printf '%d:%i:%x' "'é" "'界" "'☺"`})
}

func TestLinuxCachePrintfUnicodeEscapes(t *testing.T) {
	for _, locale := range []string{"C", "C.UTF-8"} {
		for _, script := range []string{
			`printf '\u41\u0000\x7f\u57'`,
			`printf '%b' '\ue9\u00E9\U1f642\U000000e9'`,
			`printf '\u00e9:%b\n' '\U0001F642' '\u754c'`,
			`printf '<%06.4b>' '\u2603'`,
			`printf '%b' '\ua\u4142c\U1F642\cstop' skipped`,
			`printf '\x\uQQ\U|%b' '\u\U\x!'`,
			`printf '\uD800\U00110000\U00200000\U04000000\U7FFFFFFF\UFFFFFFFF'`,
			`printf '\xEF\xBB\xBFalpha\n\u00E9\n' > unicode; rg -n alpha unicode; cat unicode`,
		} {
			t.Run(locale+"/"+script, func(t *testing.T) {
				runOracle(t, oracleCase{linuxMatrix: true, utf8: locale == "C.UTF-8", script: script})
			})
		}
	}
}
