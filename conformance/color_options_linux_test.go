package conformance

import "testing"

// Exercise the palette on non-TTY output. Changing a style never enables
// color by itself. Repeated specifications mutate only the named field.
func TestLinuxCacheCustomColors(t *testing.T) {
	for _, script := range []string{
		"rg --colors match:fg:green alpha a.txt",
		"rg --color=always --colors match:fg:green alpha a.txt",
		"rg --color=ansi --colors=match:fg:green --column -bH ph a.txt",
		"rg --color=auto --colors line:fg:yellow -n alpha a.txt",
		"rg -p --colors path:fg:black --color=never -H alpha a.txt",
		"rg -p --colors path:bg:cyan --colors line:fg:blue -H alpha a.txt",
		"rg -p --colors MATCH:FG:GREEN --colors match:style:NOBOLD --colors match:bg:Magenta a a.txt",
		"rg -p --colors match:style:underline --colors match:bg:white --colors match:style:intense alpha a.txt",
		"rg -p --colors match:style:underline --colors match:style:nounderline alpha a.txt",
		"rg -p --colors match:style:intense --colors match:style:nointense alpha a.txt",
		"rg --color=always --colors=column:fg:blue -bH --column -C1 beta a.txt",
		"rg --color=always --colors path:style:bold --colors line:bg:yellow --column --vimgrep a a.txt",
		"rg --color=always --colors path:none --colors line:none -nH alpha a.txt",
		"rg --color=always --colors match:none alpha a.txt",
		"rg --color=always --colors match:none --column -o alpha a.txt",
		"rg --color=always --colors match:none -M2 alpha a.txt",
		"rg --color=always --colors match:none -M2 --max-columns-preview alpha a.txt",
		"rg --color=always --colors match:none --colors match:fg:red a a.txt",
		"rg --color=always --colors match:none --colors match:style:bold a a.txt",
		"rg --color=always --colors match:none --colors match:style:intense a a.txt",
		"rg --color=always --colors match:fg:9 --colors match:bg:0xFE -v -nC1 beta a.txt",
		"rg --color=always --colors match:style:intense --colors match:fg:0 --colors match:bg:255 a a.txt",
		"rg --color=always --colors match:bg:0,128,255 --colors match:fg:0xff,0x80,0 a a.txt",
		"rg --color=always --colors match:none -M2 -U 'a\\nb' a.txt",
		"rg --color=always --colors match:fg:green -nU 'a\\nb' a.txt",
		"rg --color=always --colors path:fg:yellow --files --sort path .",
		"rg --color=always --colors path:fg:0x1,2,3 -l0 alpha a.txt",
		"rg --color=always --colors column:style:underline --column -n0H -C1 beta a.txt >hits; cat hits",
		"rg --colors match:none -p -o a a.txt; rg -p -o a a.txt",
		"rg --color=always --colors match:none --column -M2 --max-columns-preview alpha a.txt",
		"rg --color=always --colors match:none -o -M2 --max-columns-preview alpha a.txt",
		"rg --color=always --colors match:none -M2 --max-columns-preview --vimgrep a a.txt",
		"rg --color=always --colors match:fg:cyan -M2 --max-columns-preview --vimgrep a a.txt",
		"rg --color=always -M2 --max-columns-preview --vimgrep a a.txt",
		"rg --color=never -M2 --max-columns-preview --vimgrep a a.txt",
		"rg --color=always -M2 --vimgrep a a.txt",
		"rg --color=always --colors match:none -M2 --max-columns-preview -U --column 'a\\nb' a.txt",
		"rg --color=always --colors match:none -U 'a\\nb' a.txt",
		"rg --color=always --colors match:none -Uo 'a\\nb' a.txt",
		"rg --color=always --colors match:none -U --column 'a\\nb' a.txt",
		"rg --color=always --colors match:none -U --column -o 'a\\nb' a.txt",
		"rg --color=always --colors match:none -Uo a a.txt",
		"rg --colors",
	} {
		t.Run(script, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: script})
		})
	}
}

func TestLinuxCacheColorErrors(t *testing.T) {
	for _, spec := range []string{
		"", "bad", "line:fg", "path:style", "field:none", "field:fg:blue",
		"match:unknown:blue", "match:style:italic", "match:fg:a:b",
		"line:fg:", "match:fg:orange", "column:bg:-1", "path:bg:256",
		"line:fg:0x100", "line:fg:1,2", "path:fg:1,2,3,4",
		"match:fg:0,0,256", "match:bg:0,white,blue",
	} {
		t.Run(spec, func(t *testing.T) {
			runOracle(t, oracleCase{linuxMatrix: true, script: "rg --color=never --colors '" + spec + "' alpha a.txt"})
		})
	}
}
