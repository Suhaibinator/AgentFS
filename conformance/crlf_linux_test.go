package conformance

import "testing"

// CRLF and LF can coexist in one file. Record numbering and byte offsets
// refer to the original bytes, even for reconstructed output like -o.
func TestLinuxCacheCRLF(t *testing.T) {
	for _, args := range []string{
		"-U -nHb 'alpha\\r?\\nbeta' dos", "-U --column 'alpha\\r?\\nbeta' dos",
		"-U -n -o 'alpha\\r?\\nbeta' dos", "-U --vimgrep -n 'alpha\\r?\\nbeta' dos",
		"-U -n --column 'alpha$' dos", "-U --vimgrep 'alpha$' dos",
		"-U -nHb '\\r' dos", "-U -nbo '\\r' dos", "-U --vimgrep -b '\\r' dos",
		"-U -nbo 'a\\r?' dos", "-U -nbo 'alpha\\r' dos", "-U -nbo 'a\\n' dos",
		"-U -nbo '\\r\\n' dos", "-U -nbo '\\n' dos", "-U --vimgrep -b '\\r\\n' dos",
		"-U --vimgrep -b '\\n' dos", "-U --column -n '\\n' dos",
		"-U -n --color=always 'alpha\\r?\\nbeta' dos", "-U -r TEST 'alpha\\r?\\nbeta' dos",
		"-U --multiline-dotall 'alpha.*beta' dos", "-U -nC1 'alpha\\r\\nbeta' dos",
		"-nHb 'alpha$' dos", "-nb --column '^alpha$|lone$' dos", "-nHo 'alpha$' dos",
		"--no-crlf -n 'alpha$' dos", "-x alpha dos", "-w alpha dos",
		"-Hcl alpha dos", "-Hc alpha dos", "--count-matches a dos", "-l0 alpha dos",
		"--heading -nH alpha dos", "--heading -nH --sort path alpha a.txt dos",
		"--vimgrep -b 'alpha|^xyz' dos", "-r 'X' 'alpha$|^xyz|lone$' dos",
		"-or 'X' 'alpha$|^xyz|lone$' dos", "-or '<$1>' '(a.+a)$' dos",
		"-b -C1 alpha dos", "-b -B1 -A2 '^xyz' dos", "-v -C1 beta dos",
		"--context-separator='***' -C1 alpha dos", "--passthru -n alpha dos",
		"--color=always -Hn 'alpha|lone$|xyz' dos", "--color=always --colors match:none alpha dos",
		"--vimgrep --color=always 'a|^xyz' dos", "-no --column '^xyz|other$|lone$' dos",
		"-no '.*' dos", "-no 'other.xyz' dos", "-n 'other\\sxyz' dos", "-n '^$' dos",
		"-nbo '$' dos", "-nbo '^' dos", "-nbo 'alpha\\z' dos",
		"-M6 'alpha|beta' dos", "-M6 --max-columns-preview 'alpha|beta' dos",
		"-M6 --column --max-columns-preview 'alpha|beta' dos", "-M3 -r abc '\\w+' dos",
		"-n '\\r' dos", "-n 'alpha\\r?\\nbeta' dos", "-n '\\n' dos",
		"--null-data -o alpha dos", "--null-data --crlf -o alpha dos",
		"--null-data --no-crlf -o alpha dos", "--null-data --crlf --no-crlf -o alpha dos",
		"--files --sort path -g dos", "--sort path -g dos -n 'alpha$' .",
		"-n 'alpha$' <dos", "-n -o --column 'alpha$' <dos", "-m1 -C1 -n 'alpha$' dos",
	} {
		t.Run(args, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, prime: true, script: "rg --crlf " + args, files: []extraFile{
				{name: "dos", data: "alpha\r\nbeta\n\r\nother\rxyz\r\nnext\nalpha\nlone\r"},
			}})
		})
	}
}
