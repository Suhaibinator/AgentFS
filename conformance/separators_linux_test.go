package conformance

import "testing"

func TestLinuxCacheSeparators(t *testing.T) {
	for _, sep := range []string{"", ":", "-", "\\t", "\\n", "\\r", "\\0", "\\x3a", "\\xff", "é", "\\", "\\\\", "\\xG1", "\\xF", "\\b\\a\\v\\f", "->"} {
		for _, script := range []string{
			"rg --field-match-separator '" + sep + "' -nHb --column alpha dir/a.txt",
			"rg --field-context-separator='" + sep + "' -nHb -B1 alpha dir/a.txt",
			"rg --path-separator '" + sep + "' --files dir/a.txt",
		} {
			t.Run(script, func(t *testing.T) {
				runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script})
			})
		}
	}
	const fields = "rg --field-match-separator='=' --field-context-separator='..' --path-separator='|' "
	for _, args := range []string{
		"-B1 -nHb --column alpha dir/a.txt", "-B1 -nH0 alpha dir/a.txt",
		"-C1 -nHb --vimgrep a dir/a.txt", "-C1 -nHb --color=always a dir/a.txt",
		"-nH -v --column -C1 alpha dir/a.txt", "-H -v --vimgrep -C1 a dir/a.txt",
		"--heading -nH -B1 alpha dir/a.txt", "-nH --field-match-separator '+' alpha dir/a.txt",
		"-nHo -U 'a\\na' dir/a.txt", "-nH --crlf 'alpha$' dir/a.txt",
		"-nH -c alpha dir/a.txt", "-nH -l alpha dir/a.txt", "-nH -l0 alpha dir/a.txt",
		"-l --sort path alpha ./dir", "--files --sort path ./dir", "--files --path-separator='' ./dir/a.txt",
		"-nH alpha dir/missing", "-nH alpha dir/binary", "-nH alpha <dir/a.txt",
		"-nH -C1 --context-separator='\\x41\\t' marker dir/ctx",
		"-nH -C1 --context-separator='' marker dir/ctx",
		"-nH -C1 --no-context-separator marker dir/ctx",
		"--path-separator '\\x41\\x42' alpha dir/a.txt", "--field-match-separator",
		"--field-context-separator", "--path-separator",
	} {
		t.Run(args, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: fields + args, files: []extraFile{
				{name: "dir/binary", data: "alpha\x00beta\n"},
				{name: "dir/ctx", data: "marker\none\ntwo\nthree\nmarker\n"},
			}})
		})
	}
}
