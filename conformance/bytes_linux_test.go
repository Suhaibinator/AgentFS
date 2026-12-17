package conformance

import "testing"

// --no-unicode changes the regex alphabet. It leaves input decoding,
// display bytes, captures and byte columns in the original coordinate space.
func TestLinuxCacheByteSearch(t *testing.T) {
	for _, script := range []string{
		"rg --no-unicode -no . bytes", "rg --no-unicode -Fno é bytes",
		"rg --no-unicode -ino É bytes", "rg --no-unicode -Fino É bytes",
		"rg --no-unicode -ino '[a-z]+' bytes", "rg --no-unicode -no 'é+' bytes",
		"rg --no-unicode -no '\\xFF' bytes", "rg --no-unicode -no '\\x{E9}+' bytes",
		"rg --no-unicode -no '\\u00e9+' bytes", "rg --no-unicode -no '\\U000000e9+' bytes",
		"rg --no-unicode -no '[\\x80-\\xff]+' bytes", "rg --no-unicode -no '\\xC3\\xA9+' bytes",
		"rg --no-unicode -no '[\\x80-\\xff&&[^\\xff]]+' bytes",
		"rg --no-unicode -nob --column '\\w+' bytes", "rg --no-unicode -no '\\d+' bytes",
		"rg --no-unicode -no '\\s+' bytes", "rg --no-unicode -no '\\S+' bytes",
		"rg --no-unicode -no '[\\S]+' bytes", "rg --no-unicode -no '[\\W]+' bytes",
		"rg --no-unicode -no '\\b[ab]\\b' bytes", "rg --no-unicode -no '\\B' bytes",
		"rg --no-unicode -nw a bytes", "rg --no-unicode -nwo a bytes",
		"rg --no-unicode -nx . bytes", "rg --no-unicode -no '^.$' bytes",
		"rg --no-unicode -r '$2$1' '(.)(.)' bytes", "rg --no-unicode --count-matches . bytes",
		"rg --no-unicode -noU '\\xff\\n.' bytes", "rg --no-unicode -nvU '\\xff\\n.' bytes",
		"rg --no-unicode --crlf -no 'a.$' bytes", "rg --no-unicode -no '<.>' <bytes",
		"rg --no-unicode -no -Eutf-8 . bytes", "rg --no-unicode --unicode -no . bytes",
		"rg --unicode --no-unicode -no . bytes", "rg --no-unicode -no '(?u)\\w+' bytes",
		"rg -no '(?-u)\\xff' bytes", "rg -no '(?-u:.)' bytes", "rg -no '(?-u:\\xFF+)' bytes",
		"rg -no -e '(?-u)\\w+' -e '(?-u)\\xff' bytes",
		"rg -no --no-unicode -e '\\xFF' -e '\\xE9' bytes",
		"rg --no-unicode -no '[é]' bytes", "rg --no-unicode -no '\\pL' bytes",
		"rg --no-unicode -no '\\P{Greek}' bytes", "rg --no-unicode -no '[\\x{FF}]' bytes",
		"rg --no-unicode -no '[\\u00E9]' bytes",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: script, files: []extraFile{
				{name: "bytes", data: "aéé Äç Éß ſ 汉 字界\u3000π\t12٢\v3\n\xff\xff\nb\xffa\né\nA\n\xff\na\x83\r\n<\xe9>\n\xc3\xa9\xa9\xff"},
			}})
		})
	}
}
